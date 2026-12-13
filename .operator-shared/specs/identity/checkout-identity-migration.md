---
description: 'Contract for the automatic, noticed migration that adopts a legacy origin-keyed project identity — the trigger, destroy-before-move pipeline, home-volume claim, notice, retirement criterion, and backward compatibility.'
read_if: 'A first post-upgrade run that migrates a checkout identity; the legacy VM/state adoption, its notice or `--dry-run` "would" form; `recovered_home_volume` and the shared-legacy volume claim; the retirement criterion and guard-only endpoint; or a migration that refuses to finish or loses a home volume.'
---

# Checkout identity migration

The per-checkout identity contract lives in [checkout-identity.md](checkout-identity.md); this file owns its one-shot
adoption of a legacy identity.

## Migration (automatic, with a notice)

**Trigger**: in a repo, a legacy **state file** exists for the agent under one of the identity's legacy slugs
(the repo slug, plus any `Identity.LegacyRepoSlugs` — a bare root's path-derived slug) at
`<state>/<legacySlug>/<agent>/state.yaml` and no checkout-keyed **state file** exists at
`<state>/<checkoutSlug>/<agent>/state.yaml`. The predicate is state-**file** absence, not directory absence,
so a stray or aborted run that creates the empty checkout directory cannot permanently skip migration.
**Or** the agent's legacy **project VM** is still live under a legacy slug while no checkout-keyed state
file exists — the lost-state case of `specs/volumes/home-volume-recovery.md` (#219), where the VM is the only remaining
legacy artifact. Treating that as "brand new" would mint a fresh home volume and orphan the previous one
(credentials, files), so the VM arm adopts instead. Because destroying the VM removes the only record of its
volume, adoption first writes the mounted volume into the checkout state's `recovered_home_volume`, then
destroys the VM; home resolution (`volume.Manager.ResolveHomeVolume`) recovers that field into `home_volume`
with the current digest and fingerprints. The durable reference is what makes adoption safe from any entry
point: `stop`, `kill`, `build` and the volume commands discard the adoption result, and a `run` can still
fail after adoption but before home resolution, yet the next run recovers the volume from the state instead
of minting a fresh one. While that field is set and a legacy source (state file or VM) remains, the
trigger stays live (the non-empty marker widens the checkout state to one that reaches the source check
in the retirement trigger below), so a legacy VM left behind by a
failed destroy is torn down on the retry (the state move is then a no-op, since no legacy state file
exists), and a `volume migrate`/`reset`/`edit` accepts the pending volume as its source and clears the
marker when it commits, so the first volume op is not wedged behind an unset `home_volume` and cannot undo
itself. A shared legacy identity has one VM and therefore one home volume, so the adopting checkout first
**claims** the volume under the legacy identity in the launcher-global `RootState` (`adopted_home_volumes`,
keyed `<legacySlug>/<agent>`) and commits the claim, then writes the marker; both run under the same root
lock and before the destroy, so each survives a destroy failure and a failed marker write cannot leave the
volume recorded without an owner. A second clone that adopts the same surviving VM sees the claim, starts with its own fresh
volume instead of recovering one volume, and — before it destroys that VM — writes the **owner's** recovery marker
from the claim, so the owner's volume stays reachable even if the owner never runs again (failing the migration
closed if it cannot write it). The claim is retired once the owner folds the volume into its own state. A claim
naming a *different* volume than the live VM mounts — its own or another checkout's — is a state adoption cannot
reconcile, so it fails closed rather than destroying the VM. A corrupt or unreadable *checkout*
state makes the trigger skip migration rather than abort the run, leaving legacy VMs and state untouched
so the caller's recovery path (`RecoverHomeState`) can repair the document; reads of the *legacy* state and
a legacy VM's mounts still fail closed. A VM whose mounts cannot be read fails the adoption closed rather
than destroying it blind. Re-evaluated on each run until it fires.

**Entry points: uniform.** Every cwd-derived command that resolves the checkout slug attempts adoption —
`run`, `shell`, `stop`, `kill`, the `volume …` ops and `build` — not only the paths that write state. A
narrower set breaks in two ways: a first post-upgrade `stop` would report "no project VM found" while the
legacy VM keeps running, and a first `volume reset` or `build` would create the checkout state file,
permanently un-match the trigger, and orphan the legacy auth and home volume.

**Serialization.** Adoption runs under the host-only root flock (`state.WithRootState`,
`internal/sandbox/state/root_txn.go`), the existing precedent for a launcher-global operation that does msb
I/O (`internal/sandbox/runtimemigration/copy.go`), so two concurrent first-post-upgrade runs cannot
both destroy and move. The trigger is re-checked while the lock is held: a run that loses the race to
another checkout sees the state already moved and continues under the checkout identity instead of tripping
the incomplete-migration failure on a source that is already gone. Beyond the root lock, adoption holds
`WithKeyLocks` for every key the move touches — each legacy slug's enumerated agents plus the command's agent,
under both the legacy and the checkout slug — across the destroy and the move, so a concurrent per-key state
write or VM creation cannot interleave with them (#333).

Adoption lives in `internal/sandbox/vm`, reachable from every entry point; its destroy half reuses
`GetSandbox` → `SandboxHandle.Destroy` with the `IsReplaced` fail-closed handling of `destroyProjectVMHandle`.
The directory move is new code — the existing state helpers only delete (`RemoveHomeStateIf`) or rewrite in place
(`RecoverHomeState`) — and the move is itself the idempotence record, so adoption needs no `migrations` registry
entry; the root state is used only for the lost-state `adopted_home_volumes` claim.

**Actions**

1. **Destroy every legacy VM first, across all sources, before moving any state.** For every legacy slug,
   enumerate the agents whose state lives there (`state.StatefulAgentNames`), **plus the command's own agent**
   (so a lost-state VM that `StatefulAgentNames` cannot see is torn down too), and destroy
   `ProjectVMName({Slug: legacySlug, Agent})` identity-safely (best-effort; a gone name is fine). Doing all
   destroys before any move makes a destroy failure abort with every legacy state file still in place, so
   the next run re-fires the trigger and resumes; moving first would create the checkout state file and, on
   a later destroy failure, leave the trigger permanently satisfied — the retry would adopt the first
   source's home and strand the other source's VM, home volume and state. The move carries every agent's
   state, so a sibling agent's VM left running would keep writing the shared home volume while its next run
   recreates it under the checkout name over the same volume — and would become a `ToPrune[<legacySlug>]`
   entry (see [Prune safety](checkout-identity.md#prune-safety)).
2. **Then move** `<state>/<legacySlug>/` to `<state>/<checkoutSlug>/` (project state, `claims/`,
   `<agent>/clients/`) as a **recursive merge that never overwrites an existing file**: a free destination
   name is renamed, both-sides-directories recurses, and a colliding file or a file/directory type mismatch
   is left in the legacy location and reported. A plain rename of the whole directory fails with
   `ENOTEMPTY` whenever an aborted run left an `ensure-vm.lock` or a `clients/` entry behind — exactly the
   state the state-*file* predicate deliberately tolerates — and a one-level refusal is worse than that: if
   the collision is the `<agent>/` directory itself, the legacy state file never arrives, the predicate
   re-fires on every run, and the pipeline proceeds under the checkout identity with no state at all, which
   means a fresh home volume and silently lost agent auth. The merge is what makes the state-file predicate
   a real idempotence record: the state file always arrives, because the predicate guarantees none exists
   at the destination. An existing destination entry of any kind is never displaced — a dangling symlink
   counts as occupied, and a merged-into destination directory keeps its own permissions and contents.
   Adoption does not trust the merge silently: it re-reads the checkout-keyed state afterwards and fails
   loudly, naming the skipped paths and the legacy state file, when the state file did not arrive — the
   legacy VM is already destroyed by then, so continuing with no state (a fresh home volume, silently lost
   auth) and falling back to the legacy slug are both worse.
3. Home volume: unchanged. Its name is stored in the state's `home_volume`, so the preserved volume is
   re-resolved by name with no rename. In the VM-only arm there is no legacy state to carry the name, so
   adoption writes it into `recovered_home_volume` on the checkout state *before* the destroy, and home
   resolution (`volume.Manager.ResolveHomeVolume`) recovers it into `home_volume` with the current digest
   and fingerprints. That marker is the durable record: it survives an adoption result the caller discards
   and a run that fails before home resolution, and a `volume migrate`/`reset`/`edit` reads it as its
   source and clears it when it commits. The state-file arrival check is skipped there, because
   there is no legacy state file to arrive.
4. VM: recreated once under the new name over the preserved home volume.
5. Runner image: rebuilt under the new checkout tag (cache-assisted, see above).

Destroy-first is crash-safe: a crash between the destroy and the move leaves the legacy state in place,
so the next run re-adopts and simply recreates the VM. Move-first would leave an untracked legacy VM
that prune could then reclaim alongside the volume.

**Dry run skips adoption entirely.** Both `--dry-run` and `--dry-run-vm` skip it, because it is
all-or-nothing: a move without the destroy would orphan the legacy VM (still running against the shared home
volume, and a `ToPrune[<repoSlug>]` entry). Dry run resolves read-only against the legacy location — the rest
of the pipeline keeps the legacy identity, and the returned slug is the one the pending state was actually
found under (a bare root's path-derived slug, not always the repo slug), so nothing is presented as if the
migration had run against the wrong state — and prints the notice as a "would", with the destination paths.
Adoption is re-evaluated on every run, so deferring it costs nothing.

**Notice**: emitted once, and **explicit about everything that moved, with absolute paths** — the state
directory (old → new), the destroyed legacy VM name, the preserved home volume name, the old → new VM
name, and the old → new image tag. It is one `Warnf` call emitted before the work starts, so the notice
explains the pause rather than confirming after the fact; `Warnf` is not quiet-suppressed, so it survives
`--quiet`, and `--dry-run` prints the same block under the "would" headline. With an extra legacy identity (a bare root), the block adds a second
state-dir row and a `config dir` row for the per-slug config directory renamed onto the repo slug. The move
is the idempotence record: the legacy state file is gone afterward, so the notice does not re-fire. A legacy
identity is shared by every clone of one origin, so whichever clone runs first adopts it; the others then
find no legacy state, start with their own fresh state and home volume, and get **no notice at all** — from
their side there was nothing to migrate. That asymmetry is inherent in moving one shared identity rather
than copying it: warning the later clones would need the adoption to record something they can read.

```
Migrating this checkout to its own project identity (repository + checkout slugs).
No action needed: files, credentials and the home volume are kept; only the project VM is recreated.

  state dir     <old state dir>  ->  <new state dir>
  home volume   <home volume name>   (kept as-is)
  VM            <legacy VM name>   (destroyed)
                <new VM name>   (recreated)
  runner image  <legacy image tag>  ->  <new image tag>   (rebuilt)
```

## Retirement criterion

Adoption is a one-shot migration. Everything it accepts is pre-split state: origin- or path-keyed
`state.yaml` written by ≤0.5 (a bare root's path-derived slug is a `Identity.LegacyRepoSlugs`
legacy), or a live legacy VM left by such a release (adoption landed in 0.6.0).
It is needed only while a supported direct upgrade can still start from that state.

The trigger is the upgrade window (`../state/upgrade-window.md`): a migration is guaranteed only
while the minor that wrote its source is inside N-2. At 0.8 the supported minors are 0.6, 0.7 and
0.8, so every source adoption accepts is three or more minors behind, and the migration is eligible
for retirement from 0.8.0. Eligibility is a floor: the window is a maintenance contract, not a
startup version check, and the criterion stays met as the line moves on.

Retirement as a plain delete is destructive — a user who skipped the migration would start on a
fresh home volume and orphan their credentials and files — so the endpoint is a **guard-only**
replacement, in two steps:

1. **Guard-only detection.** Keep the trigger (a legacy-keyed state file, or a live legacy VM, while
   the checkout-keyed state file is absent or carries a non-empty `recovered_home_volume`) and
   evaluate it on the same entry points, but replace the destroy/move/claim actions with a
   fail-closed error. The checkout-state arm only lets the check reach the source loop
   (`legacyAdoptionPending` in `internal/sandbox/vm/adopt.go`): a non-empty `recovered_home_volume`
   does not fire on its own, it keeps a legacy source visible, so a legacy VM whose destroy never
   finished is not mistaken for a settled checkout. A marker with no legacy source does not fire
   (see Marker-only checkout states). The error names the stepping-stone release (the last release
   that still adopts) and tells the user to run that version once for this checkout. Nothing is
   destroyed or moved, and neither `recovered_home_volume` nor the volume claim is written. The field
   itself stays parsed and
   readable: the only writer that records a marker
   (`volume.RecordRecoveredHomeVolume`, called from the VM-only arm) goes
   with step 1. Its read-side handling stays until step 2 — `volume.Manager.ResolveHomeVolume`
   recovering the volume, the pending volume in `volume.volumeOp` (`volume/operations.go`) as the
   first volume op's source, the marker clear in `commitNewHomeVolume` (`volume/commit.go`), and the
   reference guard that protects a volume a ≤0.7 adoption left pending
   (`state.HomeVolumeReferences`, `stateHasNoHomeVolume` in `pruning/volumes.go`, the reference arm
   of `planVolumes` and `stateRemovableAfterVolumes` in `pruning/purge.go`).
2. **Delete the guard.** Only when the N-2 window no longer reaches the stepping-stone release, or by
   an explicit decision recorded here, and only once the two conditions below are settled. They are
   the residual sources the guard's detection keeps live after adoption is gone.

**Config-only bare roots.** A bare root's path-derived per-slug config directory is migrated only
inside an adoption; adoption never moves it on its own, and adoption does not run when there is no
legacy state file and no live legacy VM (`migrateLegacyConfigDirs` is called after the destroy, from
the trigger-gated `AdoptLegacyIdentity`). A bare root holding only path-keyed config therefore has no
trigger at all, and `effectiveConfigSlug` (`reprovision.EffectiveConfigSlug`) is the sole reader of
that directory — both at the CLI boundary and again in `prepare`'s resolve-identity stage. Step 1
fails closed on such a root only if its guard trigger is widened to the legacy config directory
(`SlugHasUserInputs`, as the fallback already tests); otherwise the root waits for the human step. So
the guard-only release must either keep that fallback or migrate the directory independently
(`configpaths.UserSlugConfigDir(legacySlug)` → `UserSlugConfigDir(RepoSlug)`, only when the target
holds no per-slug input, reported like the adoption's `config dir` row), so no path-keyed config is
dropped silently. Deleting `effectiveConfigSlug` in step 2 is allowed only after one of them holds.

**Marker-only checkout states.** A VM-only adoption invoked from any entry point (`stop` included)
distinguishes the checkout with `recovered_home_volume` alone: it writes the marker, then destroys the
legacy VM, and the state file can carry no `home_volume` yet. Only home resolution
(`volume.Manager.ResolveHomeVolume`) or a volume op (`volume.volumeOp`) commits the volume and clears
the marker; neither runs for `stop`/`kill`/`build`, picking up the marker is best-effort
(`commitHomeVolumePlan` warns when its state write fails), and whoever made the legacy VM disappear
(`stop --remove`, a kill, prune) leaves the marker as the volume's only reference. Once the legacy VM
is gone and no legacy state file remains, the guard trigger does not fire either: the checkout-state
arm is only a pass-through to the legacy source loop, and the loop finds nothing. While a legacy
source does remain, the marker keeps that arm open (`legacyAdoptionPending` treats a non-empty marker
as unmigrated), and `run`/`shell` fail closed on the stepping-stone error. Nor does prune trigger
adoption (it cannot recover: it lacks the checkout context), and a command that is not one of the
entry points (the `config …` commands, `list`) does not trigger it either. So until the marker is
resolved, the reference guard — not adoption, and not the guard's error — is what keeps the volume;
the `run`/`shell` that recovers it do so through `ResolveHomeVolume`. The marker recovery and the
reference guard (`HomeVolumeReferences`; the pending-volume cases in `pruning/volumes.go` and
`pruning/purge.go`; `volumeOp`'s source) stay until every pending marker is resolved, and the
guard-only release must resolve the marker rather than delete its reads — either by folding
`recovered_home_volume` into `home_volume` (clearing it, as `ResolveHomeVolume` does) in the
guard-only release's own pass, or by migrating pending markers in the same independent pass that
migrates config directories. Removing the reads without resolving the marker lets
the next run mint `HomeVolumeName(k)` and leave the saved home unreferenced: prune then reclaims it,
and the volume command API reports the checkout as having no home volume.

**Both marker-resolution options are conditional on a finished teardown.** Clearing the marker is what
the guard trigger reads as "this checkout is settled", so a clear or a fold that runs while a legacy
source survives settles a checkout that was never migrated: a legacy VM destroy that failed leaves the
marker set and the VM running, and once the marker is empty the trigger stops probing the VM, so the
stepping-stone error never fires and the legacy VM and state stay in place silently. `ResolveHomeVolume`
is only safe because `run`/`shell` reach it through the trigger, which fails closed first. A pass that
runs outside that trigger (the guard-only release's own, or the independent pass) must therefore, for
each checkout it would clear or fold, first confirm two things:

- no legacy state file remains under any of the checkout's legacy slugs (each `state.ReadState` of
  `state.Key{Slug: legacySlug, Agent: agentName}` reports `state.ErrStateNotFound`; any other read error
  withholds the resolution);
- no live legacy project VM remains for any of them (`ProjectVMHomeVolume` reports not-exists for each
  `state.Key{Slug: legacySlug, Agent: agentName}`; a lookup error withholds it).

Until both hold, the pass keeps the marker and the guard trigger active — it leaves
`recovered_home_volume` in place, which is what keeps the checkout-state arm letting the source loop
reach the surviving legacy VM or state file — and keeps reporting the legacy identity as pending
rather than settling the checkout. Only then does it fold the marker into `home_volume` and clear it.
The same condition binds the fold: folding is the same settlement, written as
`home_volume: <marked volume>` with the marker dropped, so it too may run only once neither source
remains. (The code's current clear path is `ResolveHomeVolume`'s recovery commit and
malformed or unreadable entries (such as `commitHomeVolumePlan`'s best-effort state write), neither of
which checks for a surviving legacy source; their safety rests on the `run`/`shell` trigger failing
closed before them, not on a check of their own.)

Step 1 removes the migration but keeps detection; step 2 drops the marker's read side and the rest,
subject to the two conditions above. Together they delete:

- `internal/sandbox/vm/adopt.go`: the destroy-before-move pipeline, the state-directory merge, the
  legacy config-directory rename, the lost-state VM-only arm, the dry-run "would" notice, and the
  notice.
- Its entry-point calls (`run`, `shell`, `stop`, `kill`, the `volume …` ops, `build`) stay through
  step 1, which keeps evaluating the trigger there; they go with the guard in step 2.
- The `IdentityAdoption` surface (`Slug`, `Pending`, `Applied`) and its resolve-identity plumbing.
  `Pending` and `Applied` are written but read only by tests (#1042 P0-2 in the removal tracker);
  they retire with the type rather than as a separate cleanup.
- The shared-legacy volume claim: `volume/adoption_claims.go`, `RootState.AdoptedHomeVolumes`, and
  `state.AdoptedHomeVolume`.
- The lost-state recovery marker — its writer with step 1, and
  `volume/recovered_home_volume.go`, `HomeState.RecoveredHomeVolume`, and the `RecoveredHomeVolume`
  handling in `state/references.go`, `pruning/volumes.go`, `pruning/purge.go`, `volume/commit.go`,
  and `volume/operations.go` only once no pending marker is left (step 2). That includes the prune
  reference guard that keeps a pending volume alive.
- The read-only legacy config fallback (`effectiveConfigSlug` in `cmd/agents-sandbox`, and
  `prepare`'s recomputation through `reprovision.EffectiveConfigSlug`), which exists because the
  resolver is built before a bare root's per-slug config directory is renamed — only once the
  fallback is no longer the sole reader of an unmigrated config directory (step 2).
- Adoption assertions in roughly 20 test files.

Removing the two persisted fields needs a schema bump, against whichever versions are current then:
dropping `HomeState.RecoveredHomeVolume` bumps `HomeStateSchema` (6 at writing), and dropping
`RootState.AdoptedHomeVolumes` bumps `RootStateSchema` (4 at writing), each with its pinned field set
in `internal/sandbox/state/schema_test.go` and the feature-owned section registry in
`../state/state-model.md` updated. The release that retires the migration moves the adoption row of
the `../state/upgrade-window.md` register to the guard-only endpoint, then removes it with the guard.

## Backwards compatibility

- Per-slug user config: unchanged path, shared across clones, no migration.
- Home volume and its auth/data: preserved; only the VM is recreated.
- State: preserved by the directory move (including fingerprints and upgrade/provenance fields).
- Image: rebuilt once under the new tag (cache-assisted); cannot be re-tagged.
- Non-repo folders: unchanged.
- Nested/bare worktrees: unchanged sharing (one VM per checkout).
- Outside worktrees: own identity (was: warned and bound CWD — a worktree of a checkout no longer shares that checkout's VM, state or volume).

