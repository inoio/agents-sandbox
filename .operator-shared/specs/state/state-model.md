---
description: 'Contract for how the launcher persists state - launcher-global state is one root `state.yaml` document (with the `updates:` namespace and silent legacy read-side normalization), per-project state is `HomeState` `state.yaml` plus the transient keyed `pending-image.yaml` sidecar, every read-modify-write goes through one locked transaction per document (`WithHomeState`/`RecoverHomeState`/`WithRootState`/`RemoveHomeStateIf`), locks live under `<root>/locks/` including image-build, background-job, and pending-image coordination locks and are never deleted, and `internal/atomicwrite` makes each write crash-durable with an installed-write error marker.'
read_if: 'Adding or changing launcher-global persisted state or the root `state.yaml` shape; registering a feature-owned section in the state registry; changing any project/launcher state read-modify-write; the pending-image sidecar or its mutation APIs; the state locking primitives, image-build/background-job/pending-image locks, or lock ordering; recovery; `internal/upgrade`''s state seam; the legacy top-level `agents:` normalization; the upgrade window that retires old-state migrations; or `internal/atomicwrite` and the callers that roll back a resource after a failed state write (the volume home actions).'
---

# State model

## Documents and scope

Launcher-global state is **one document**, root `state.yaml`. A new launcher-global decision becomes a **key/section inside that document, never a new file**, so the root file count stays fixed as features are added. Per-project+agent durable state follows the same one-document rule in `HomeState` `state.yaml`; the one deliberate sidecar is the transient `pending-image.yaml` background-image marker.

| Scope | Cardinality | Where |
|---|---|---|
| launcher-global | 1 | root `state.yaml` |
| per-agent | few | `<root>/<agent>/…` |
| per-project+agent | grows with projects | `<root>/<slug>/<agent>/state.yaml`, plus transient `pending-image.yaml` |

The per-project+agent layout and the per-agent `config-migration.yaml` scope (`<root>/<agent>/config-migration.yaml`) are unchanged — `config-migration.yaml` is already scope-based.

**Pending-image sidecar exception.** `<root>/<slug>/<agent>/pending-image.yaml` (`state.PendingImage`) records the transient deferred runner-image reservation/adoption marker. It is a separate versioned envelope (its own schema, unchanged `HomeState` schema) so a background build's `building`/`built`/`loaded` lifecycle never alters `HomeState` and older binaries ignore it. Its fields are `status` (`building`, `built`, `loaded`), optional `source_signature`, `agent_version`, `digest`, `ref`, `reused_ref` (a cache reference to reuse that must stay protected until the `loaded` marker names the final ref), and `created_at`; it has no trigger field. Markers are prune/adoption state only and are never coupled to `offered_versions`: clearing one never changes `HomeState`. It is keyed per `(slug, agent)`, written and cleared atomically through the locked mutation APIs below, and enumerated by walking the state root. New durable project state still belongs in `HomeState`; only transient image-rebuild markers use this sidecar.

### Root document shape

```yaml
migrations:                 # unchanged; runtime_home, legacy_runtime_notice
  runtime_home: { … }
updates:
  launcher:                 # was upgrade.json (internal/upgrade)
    last_checked: "2026-10-21T09:00:00Z"
    dismissed_versions: ["1.5.2"]
  agents:                   # was the top-level `agents:` key
    opencode2:
      last_checked: "2026-10-21T09:00:00Z"
      latest_version: "0.8.0"
```

- One `updates:` namespace, children `launcher` (agents-sandbox itself, from the retired `upgrade.json`) and `agents` (update-check state for the tools baked into the runner image).
- Field name is `last_checked` everywhere; `upgrade.json`'s `last_check` is gone.
- `dismissed_versions` ("the user said do not notify me") and the per-agent `latest_version` cache keep their existing semantics.
- `updates:` and its `launcher`/`agents` children omit themselves when empty via an `IsZero()` method (yaml.v4 honours `IsZeroer` for `omitempty` on a value struct; `time.Time` is handled natively).

This document owns the **shape and placement** of launcher-global state; `specs/state/upgrade-state.md` owns the **semantics** of the agent check state. The `RootState.updates.agents` field path is the current shape.

### Feature-owned sections

The document schema stays in `state`; each feature section's accessors and policy live in the package that owns the feature. This table is the complete registry of those sections. `pure` means the accessor runs inside a transaction its caller already holds; `txn` means it opens its own (`WithHomeState`/`WithRootState`). A `pure` accessor must never open a transaction — flock is not reentrant, so doing so inside an open closure self-deadlocks.

| Document field | Wire type in `state` | Owning package | Accessors |
|---|---|---|---|
| `home.recovered_home_volume` | `HomeState.RecoveredHomeVolume` (`string`) | `internal/sandbox/volume` | read-side only: recovered by `volume.Manager.ResolveHomeVolume` and used as a volume-op source; its former writer was removed with identity adoption |
| `home.home_manifest` | `HomeState.HomeManifest` (`string`) | `internal/sandbox/volume` | `volume.Manager.syncHomeManifestOnKeep` reads it as the merge base through lock-free `state.ReadState` (not a transaction); `volume.Manager.recordHomeImageAndManifest` (`txn`) writes the digest, manifest, and cleared pending-sync flag under a volume/manifest compare-and-set guard, `volume.Manager.RecordHomeImage` (`txn`) writes the digest and clears the pending-sync flag, `volume.Manager.commitNewHomeVolume` (`txn`) writes the replacement volume's manifest and pending-sync flag under a home-volume compare-and-set guard, and `volume.Manager.EnsureNewHome` (`txn`) writes a fresh volume's manifest through `RecoverHomeState`; recovery clears it when adopting a different volume |
| `home.pending_home_sync` | `HomeState.PendingHomeSync` (`bool`) | `internal/sandbox/volume` | `commitNewHomeVolume` sets it when a reused retained replacement's seed baseline is recorded beside the current digest (`pure`); `prepare.resolveReconfigDecision` reads it to resolve the keep action even with an unchanged digest, `syncHomeManifestOnKeep` (`recordHomeImageAndManifest`/`RecordHomeImage`) and replacement commits clear it, and recovery clears it when adopting a different volume (`txn`/`pure`) |
| `home.retained_home_volumes` | `HomeState.RetainedHomeVolumes` (`[]string`) | `internal/sandbox/volume` | unexported `markRetainedReplacement` (appends one record per kept volume without dropping earlier ones, and never records the home volume)/`clearRetainedRecord` (`txn`, the latter behind `RemoveVolume`'s best-effort release scan and the real-path stale clear), read-only `reuseRetainedReplacement`, reached from `volumeOp`, `handleCommitFailure`, `RemoveVolume`, and the purge; `commitNewHomeVolume` clears the matching record (`pure`), and `EnsureNewHome`/recovery rewrites preserve the list — kept-replacement records of failed edits (spec `../volumes/runtime-management-commands.md`) |
| `home.retained_home_volume_manifests` | `HomeState.RetainedHomeVolumeManifests` (`map[string]string`) | `internal/sandbox/volume` | unexported `markRetainedReplacement` records the seed image's canonical home manifest when a fresh replacement is retained (absent when the seed baseline is unknown), `clearRetainedRecord`/`commitNewHomeVolume` drop the matching entry, and `volumeOp` uses the retained entry instead of the current image's manifest when reusing a retained replacement (`txn`/`pure`), with `EnsureNewHome`/recovery rewrites preserving the map — seed baseline of retained replacements (spec `../volumes/runtime-management-commands.md`) |
| `home.resource_pressure` | `ResourcePressureState` | `internal/sandbox/resourceproposal` | unexported `recordResourcePressure`, `markResourcePressureOffered` (`txn`), reached through the `...BestEffort` wrappers |
| `home.disk_pressure` | `DiskPressureState` | `internal/sandbox/resourceproposal` | unexported `recordDiskPressure`, `markDiskPressureOffered`, `clearDiskPressure` (`txn`), reached through the `...BestEffort` wrappers |
| `home.learn` | `LearnSession`, `LearnManifestEntry` | `internal/sandbox/learn` | `learn.RecordSession` (`txn`), `learn.ReadSession` (snapshot read), `learn.ClearSession` and `learn.ClearReviewedSession` (`txn`) |
| `home.login_shell` | `LoginShellState` | `internal/sandbox/loginshell` | `loginshell.Ensure` (lock-free `state.ReadState` snapshot; best-effort record inside its own `WithHomeState`) |
| `root.migrations` | `Migration`, `MigrationStatus` | `internal/sandbox/runtimemigration` | unexported `migration`/`setMigration` (`pure`) |
| `root.adopted_home_volumes` | `AdoptedHomeVolume` | `internal/sandbox/volume` | read-side only: `volume.AdoptedHomeVolume`, `volume.AdoptionClaims`, `volume.RemoveAdoptionClaim` (`pure`); unexported `forgetAdoptedHomeVolume` (`pure`), `clearAdoptedHomeVolume` (`txn`); the claim writer was removed with identity adoption |
| `root.project_trust` | `ApprovedProjectLayer`, `TrustedInput` | `internal/projecttrust` | unexported `approvedProjectLayer`/`approveProjectLayer` (`pure`) |
| `root.group_trust` | `ApprovedProjectLayer`, `TrustedInput` | `internal/projecttrust` | unexported `approvedGroupLayer`/`approveGroupLayer` (`pure`); `LoadGroupApproval`/`RecordGroupApproval` (`txn`) |
| `root.learn_declines` | `LearnDecline` | `internal/sandbox/analyser` | unexported `recordLearnDecline`/`learnDeclined` (`txn`) |
| `root.first_runs` | `FirstRunRecord`, `FirstRunChoice` | `internal/firstrun` | `firstrun.ReadFirstRun` (`txn`); unexported `recordFirstRun` (`txn`) |

**Admission rule.** A feature adds a section to a shared document only when its marker is genuinely launcher-global or per-project (never a new file — see [Documents and scope](#documents-and-scope)), and its owner is added to this table in the same change. The section's read/record/mark/clear functions live with that owner, written against the exported document fields through the transaction primitives; `state` gains no accessor.

**Pending-image sidecar APIs.** The per-key marker is mutated only through `state.WritePendingImage` (create or validated replace), `state.UpdatePendingImage` (read-modify-write), `state.UpdatePendingImageReusedRef` (selects a reusable cache ref under the shared coordination lock, outside the home lock, then records it), `state.ClearPendingImage`, and `state.ClearExpiredPendingImage` (re-reads and re-checks expiry under the locks). Each mutation takes the shared pending-image coordination lock and then the key's home lock, validates the existing marker before replacing it, and fails closed on unreadable/unsupported markers. None of them reads or writes `HomeState` or `offered_versions`. `state.ReadPendingImage` reads one key and `state.PendingImages` walks the state root.

**Retained core.** These are deliberately not feature-owned: they are lifecycle/core facts whose policy already lives outside `state` or is cross-cutting.

- Config fingerprints (`env_state`, `secret_state`, `network_state`, `mount_state`) — reconfig decision core.
- `learn_recording` (`HomeState.LearnRecording bool`) — retained-core marker that the VM was created with the learn-mode observation overlay, whose recording proxy is launcher state rather than user config. Its write policy lives with the creation fingerprint writes (`Fingerprints.LearnRecording`, seeded and persisted by prepare), and the reconfig decision reads it to present the overlay's removal as the recording end (`specs/vm/reconfig-decision.md`, [learn-mode channel](../onboarding/learn-mode/observation-channel.md)).
- `pending_live_modify` (`HomeState.PendingLiveModify *PendingLiveModifyState`: `kind` = `env`|`mount`, `token`) — retained-core per-project pre-mutation record for live env/mount modification. `prepare.beginPendingLiveModify` writes it with a fresh ownership token under `WithHomeState` before any live `Modify` or owed follow-up runs, leaving every fingerprint untouched; an unfinished record of the opposite kind is rejected fail-closed without changing the record or fingerprints, while same-kind resumption mints a fresh token. Missing/corrupt state or a failed record write also fails closed and aborts the live action before VM mutation via the fallback/defer rule. Planning treats the record's kind as changed independently of fingerprint equality (covering config revert and crash recovery). `prepare.ownsPendingLiveModify` verifies the persisted record's kind and token at setup entry and again before the Docker/ready hook phases and each in-place or forced daemon restart; a replaced/completed record or read error fails closed and skips the gated follow-up, forced restart, and completion; a launch that booted the VM (created or started) keeps its boot pipeline when an env record is replaced, while a started mount launch yields those phases to the replacing mount record and a created mount launch is not downgraded and keeps its boot phases. Startup-phase hooks run after the entry check and before the mid-pipeline recheck, so ownership loss during startup does not stop the hook already running. `prepare.completePendingLiveModify` commits only the matching kind's verified fingerprint and clears the record in one token-checked `WithHomeState` transaction after the follow-up succeeds, provisioning succeeded, and the parent context remained active (a connected daemonless env change commits once verification succeeds; a canceled ready hook retains the record); a stale token or mismatched kind changes nothing, leaving a newer record and its fingerprint untouched. A fresh VM creation/recreate's `persistFingerprints` writes all desired fingerprints and clears any pending record under the exclusive project lock (`OnVMCreated`). `HomeStateSchema` 9 is that record's version: versions 7 and 8 pinned the retired per-path marker flags/tokens, and version 9 defines `pending_live_modify` (`pending_live_modify.kind`, `pending_live_modify.token`); schema 9 has not shipped, so no migration from the earlier unreleased marker shapes is kept.
- `agent_version`, `agent_source`, `docker_source` — runner-image provenance, written by `prepare`/`cmd`, read during recovery and upgrade.
- `offered_versions` (`HomeState.Offered`/`MarkOffered`) — the explicit "don't offer this agent upgrade again" set, owned by `prepare`'s upgrade decision and written only for that explicit choice.
- `updates` (`launcher`, `agents`) — update-check state with its own contract in [upgrade-state.md](upgrade-state.md).

### Backwards compatibility (silent, no user interaction)

One legacy source is recognized on read. Nothing prompts.

**Legacy top-level `state.yaml` `agents:` → `updates.agents`.** Handled in the pure parse step: it recognises the old key and normalises it in memory, so the next `Commit` writes the new shape and the old key disappears. Purely a read-side normalization; no separate migration file. The key is decoded into its own single-field struct, **never a mirror of `RootState`**: a mirror silently drops every field it does not restate, which is how the `adopted_home_volumes` registry would have been lost on the next write. The new shape wins wholesale — a non-empty `updates.agents` means the legacy key is ignored and never decoded, so a malformed legacy value fails the read only when `updates.agents` is empty.

The retired `upgrade.json` and `updater.yaml` folds are gone: their ≤0.5 sources fell outside the upgrade window ([upgrade-window.md](upgrade-window.md)), and losing their check cadence, dismissals, or offered set costs at most one extra check or prompt. A launcher that still holds either file ignores it and leaves it on disk. These are **internal state files**, not user-facing config, so their removal needs **no entry in the user-facing deprecation register** (which covers flags, config keys, env vars, commands); the release notes name them.

### `internal/upgrade` state seam

`internal/upgrade` used to own its own JSON file via `Options.StatePath`. It now takes an injected `Store` (`Load`, `Update`) so it does **not** import `internal/sandbox/state`; `cmd` wires `launcherStore`, which maps the seam onto `updates.launcher` through `state.WithRootState`. A nil `Store` falls back to an in-memory one, preserving the unlimited test seam. A `Load` error is non-fatal: `Check` reports it verbose and returns no result rather than failing the run.

`Update(mutate func(*LauncherState)) error` is the **only** mutation, and it applies `mutate` to the state as it exists at write time, inside one locked transaction. There is deliberately no `Save`: a caller that loaded a snapshot and wrote it back later would clobber a concurrent launcher's newer dismissal or check time. Every writer merges through `Update`.

### Invariants

- A `--dry-run` writes nothing: the legacy read-side normalization is in-memory and the check never persists in the side-effect-free preview.
- A corrupt root document is never clobbered: `WithRootState` returns an error and the closure never runs.
- Every root-state mutation goes through `WithRootState`; contention defers (`blocking=false`) rather than blocking startup or prompting.
- A feature section's accessors live with its owning package; `state` owns the schema, the transaction
  primitives, the path helpers, and the retained core (see [Feature-owned sections](#feature-owned-sections)).
- **One binary per install.** A binary that predates this change does not know the `updates:` key, so if it writes the root document it drops that section (the upgrade-check cache and dismissals); the sections it does know (`migrations:`) survive. Accepted — the state root is internal 0.x state and the alternative (a transitional dual-write of the legacy keys) would contradict the one-document rule. No dual-write.

## Locked transactions

Correctness is structural, not per-call-site discipline: one locked transaction per document holds the lock across read → mutate → write, so no caller has to pick the right lock, remember it, or carry forward another writer's fields by convention.

- One locked transaction primitive per document (`WithHomeState`, `WithRootState`) that holds the lock across read → mutate → write.
- No exported lock-free write path. `WriteState`, `WriteRootState`, `UpdateRootState`, `LockHomeState`, `LockRootState`, and `ReplaceHomeState` are not part of the mutation API.
- Recovery is the only wholesale writer, expressed as a transaction so it is auditable and carries forward the fields it does not own.
- Lock files are never deleted, so a held flock can never be bypassed by an unlink.
- A same-process double-lock fails fast instead of self-deadlocking.
- The read→decide→write window closes: a writer either reads inside the transaction or guards the final write with a compare-and-set precondition checked inside it.
- `HomeState` stays one file; field preservation is enforced by the read-modify-write transaction, not by separate per-concern files.
- Locks are not reentrant, per-field, or optimistic. Lock granularity keeps the home lock one per `(slug, agent)` and the root lock machine-global; the per-key `image-build.lock` and `image-rebuild-job.lock` files and the machine-global `pending-image-prune.lock` coordination lock are separate scope locks (not per-field locks), all under the never-deleted `<root>/locks/` tree.
- Lock acquisition order is fixed: root → per-key (project-VM, then home when both are held; a standalone home transaction takes home alone); no path takes a per-key lock and then the root lock. The per-volume advisory write lock (`locks/home-volume-write-<hash>.lock`, keyed by volume name rather than slug) serializes a keep merge's volume write (taken while the keep path holds the key's project-VM lock) with a writable `volume edit` session (which takes the key's project-VM lock first, rechecks that no project VM is active under it, then waits for the volume write lock, holding both for the whole operation including the interactive session); it is taken before the home lock by both, and a keep merge waits on it rather than racing an edit session. A boot-scoped run takes the per-key `boot-setup.lock` before `ensure-vm.lock` for the written-home-files handover; no holder of `ensure-vm.lock` (creation/start, client lease, destroy) takes `boot-setup.lock`, so the order cannot deadlock. Background image locks nest as per-key `image-rebuild-job.lock` → `image-build.lock` (during the build/load) → shared pending-image coordination lock (`locks/pending-image-prune.lock`) → key home lock; the reused-ref marker update runs under the build lock before loading. A per-key background-job lock attempt takes the shared pending-image coordination lock non-blockingly before opening the job-lock file, returning `state.ErrPendingImagePruneInProgress` on prune contention instead of waiting. A prune takes the pending-image coordination lock exclusively across its marker refresh and sweeps and only probes per-key job locks non-blockingly (never waits on the reverse edge), so the order cannot deadlock.
- On-disk schema changes are versioned in `internal/sandbox/state/schema.go`: `HomeStateSchema` is 15 (`pending_home_sync`, the unfinished keep sync of a reused retained replacement owned by `internal/sandbox/volume`; 14 added `retained_home_volume_manifests`, the seed baseline of retained replacements owned by `internal/sandbox/volume`; 13 added `home_manifest`, owned by `internal/sandbox/volume`; 12 added `learn_recording`, the marker a VM created with the learn-mode observation overlay carries; 11 pinned `retained_home_volumes`, the failed edits' kept-replacement records owned by `specs/volumes/runtime-management-commands.md`; 10 pinned `host_copy_settled_volume` for drop-in provisioning; 9 added `pending_live_modify`, see Retained core) and `RootStateSchema` is 5 (including `group_trust` for approved project-group config). The new on-disk file is the deliberate transient `pending-image.yaml` sidecar with its own versioned schema (outside `HomeState`), keyed per `(slug, agent)` for keyed background-rebuild reservations/adoption; `RootState` gains no keyed section.
- `offered_versions` does not survive a total state loss; the accepted cost is at most one extra ordinary upgrade prompt. No second durable project document is introduced: `HomeState` stays the project's durable state file and `pending-image.yaml` is the transient sidecar exception described above.
- The primitive is a function that scopes a lock, not a storage abstraction, repository pattern, or event log.

Constraints: flock is not reentrant, so a single call path must never take the same key's lock twice; the root lock is held for a long time by an in-flight runtime-home copy campaign (minutes), so non-blocking acquirers must defer, not queue; many test packages seed state directly through the transaction API; the `../testing/test-isolation.md` fail-fast seams and the near-100% coverage bar apply.

### Home transaction

```go
// WithHomeState holds the (slug,agent) home lock across read -> fn -> one write.
// exists reports whether a readable state file was present. A corrupt/unreadable
// document is an error and is never written. fn returns whether to write and may
// fail, so a caller can abort a stale write; a false/nil write is a read-only no-op.
func WithHomeState(k Key, fn func(cur *HomeState, exists bool) (write bool, err error)) error

// RecoverHomeState is WithHomeState with repair semantics: a missing OR corrupt
// document hands fn an empty HomeState, so recovery can rebuild and repair it.
// It is the only path that may discard an unreadable document; recovery owns it.
func RecoverHomeState(k Key, fn func(cur *HomeState, exists bool) (write bool, err error)) error
```

Every writer maps to one call:

| Writer | Transaction callback |
|---|---|
| `UpdateHomeState(k, mutate)` (create-if-missing) | ignore `exists`; `mutate(cur)`; return `true, nil` |
| `UpdateExistingHomeState(k, mutate)` (skip-if-missing) | `if !exists { return false, nil }`; `mutate(cur)`; return `true, nil` |
| `ReplaceHomeState(k, hs)` (recovery) | `RecoverHomeState`; build recovered state into `cur`; return `true, nil` |
| pre-resolution offered/version recovery | `if !exists { return false, nil }`; mutate; return `true, nil` |
| recovery carry-forward | `RecoverHomeState`; if `exists`, carry every field not owned; else rebuild from image facts |

Because `fn` mutates the *current* document in place, a writer that touches only one field cannot drop another's — the concurrency half of field preservation is gone by construction. `RecoverHomeState` is the sole wholesale/repair entry, so "recovery is the only wholesale writer" is enforced at the API.

Only home resolution and recovery may **create** the document, because they own the volume-naming write. Every other writer takes the `UpdateExistingHomeState` shape (`if !exists { return false, nil }`), including the two that run after a VM is created: `prepare.persistFingerprints` and `vm.recordImageProvenance`. Creating a document there would persist `home_volume: ""` — `HomeVolume` has no `omitempty` — and the next run's home resolution would then try to resolve the empty name, hard-failing on a non-absence error or warning about a missing `""` volume.

`EnsureNewHome` intentionally writes a fresh fingerprint-seeded state with no upgrade carry-forward: it runs only when a readable state's recorded volume is gone **and** no live volume can be recovered, so there is no prior home to preserve. The resulting `agent_version` loss self-heals via `recordImageProvenance` on the next boot, and `offered_versions` loss is the same accepted at-most-one-extra-prompt cost as total loss.

### Lock boundary for multi-step flows

The home lock is **never held across external msb I/O** (volume creation, prefill, or a whole-home copy, which can take minutes). Those flows keep I/O outside the lock and close the TOCTOU with a compare-and-set guard inside the final transaction: re-read, verify the precondition still holds (e.g. `cur.HomeVolume == oldVolume`), and either commit the new value or fail with a CAS error the caller surfaces (`home volume changed concurrently (want …, have …)`). This closes the lost-update without a minutes-long lock, and is why the callback returns an error rather than only a bool.

`EnsureNewHome` uses the snapshot that home resolution observed when it decided a fresh volume is needed. When the commit transaction finds a different, non-empty `home_volume`, it writes nothing, returns the committed state, and removes the volume it just created. If a review appeared or changed while the home reference stayed the same, it aborts the replacement so the retry can account for the review. Its generated name has second granularity, so a create that fails with `msb.IsVolumeAlreadyExists` waits for the next second and retries (bounded).

Resolution reads (`ResolveHomeVolume`, `volumeOp`, `RecordHomeImage`) stay lock-free *snapshots*: the volume flows are already fenced by `checkForActiveVMs`, and every write they inform is guarded by the CAS above.

### Root transaction

The copy campaign legitimately checkpoints (writes after each volume) so a crash resumes; simple writers write once. One primitive serves both by exposing an explicit commit within a held lock:

```go
type RootTxn struct { /* current *RootState */ }
func (t *RootTxn) State() *RootState
func (t *RootTxn) Commit() error // write current; repeatable

// WithRootState acquires the root lock (blocking or non-blocking) for the
// closure. ok=false when non-blocking and contended; the caller defers.
func WithRootState(blocking bool, fn func(*RootTxn) error) (ok bool, err error)
```

- `availableAgentUpgrade`/`checkAgentUpgrade` (root-state read/persist) / `migrateLegacyUpdaterState`: `blocking=false`; `fn` mutates `State()` and `Commit()`s once.
- `CopyVolumes`: `blocking=true`; `fn` runs the whole campaign and `Commit()`s after each volume (preserving exact crash-resume); `saveMigration` becomes a `Commit`.
- `finalizeCompletedCampaign` / `dismissMigration`: `blocking=true`, re-read under the lock, commit once.

### Recovery

Recovery is the only wholesale writer, expressed as a `RecoverHomeState` transaction. The callback lives in the `volume` package (which already has msb/image access, via `applyRecoveredHomeState`); the `state` package owns only the lock-and-write, so there is no import cycle.

- `exists` (readable prior) with no pending identity-adoption marker: recovery owns exactly `home_volume`, `image_digest`, clearing `recovered_home_volume`, and clearing `home_manifest` and `pending_home_sync` when the recovered volume differs from the prior one (the manifest and pending sync belong to the prior volume; they are preserved when the recovered volume is unchanged); it mutates the document in place and overwrites only those, so every other field — provenance, `offered_versions`, fingerprints, `login_shell`, pressure markers, and any field added later — survives by default; the home-bound `learn` record is the exception, governed by the next rule.
- Preserve a readable `learn` record only when it names the recovered volume, including recovery from a pending
  adoption marker; retire a mismatched `learn` record. Recovery rechecks both home references under the home lock.
  Reset and migrate retire a mismatched `learn` record in the same transaction that installs the replacement home.
- corrupt, missing, or carrying a pending identity-adoption marker: rebuild from reality — `home_volume`/`image_digest` from the recovered values, fingerprints seeded from the desired set — rather than writing blanks. `agent_version` is left empty here (this callback does not read the image label) and self-heals via `recordImageProvenance` on the next boot; `agent_source`/`docker_source` likewise require a running sandbox to read (`/etc/agents-sandbox/agent-source`) and self-heal the same way. `offered_versions` is not recoverable and is left empty (accepted cost).

`ReplaceHomeState` is unexported, so no other package can wholesale-write a `HomeState` except through `RecoverHomeState`.

### Locks are never deleted, and removal is locked

Lock files live in a dedicated `<root>/locks/` directory, which `RemoveHomeStateIf`, pruning, and every other path never touch:

- `locks/root.lock` — launcher root state lock.
- `locks/<slug>/<agent>.lock` — per-key home lock (or `locks/<slug>/legacy.lock` for an agent-less legacy key).
- `locks/<slug>/<agent>/ensure-vm.lock` — per-key project-VM creation/starter/destroy lock, composed by `state.ProjectVMLockDir` and `state.ProjectVMLockName`.
- `locks/<slug>/<agent>/boot-setup.lock` — per-key boot-setup lock (`AcquireBootSetupLock`), held by a run that owes the boot setup from before the home-file handover through its ready hooks; a second boot-scoped run waits interruptibly, and ordinary connects never take it.
- `locks/<slug>/<agent>/image-build.lock` — per-key runner-image build and microsandbox-load serialization (`AcquireImageBuildLock`).
- `locks/<slug>/<agent>/image-rebuild-job.lock` — per-key background-image job liveness lock, acquired at background disposition and handed off to the materializer (`TryAcquirePendingImageJobLock`), held until the task finishes or a failed prepare releases it. `TryAcquirePendingImageJobLock` takes the shared pending-image coordination lock non-blockingly before creating/opening this file: a held prune lock returns an error wrapping `state.ErrPendingImagePruneInProgress`, while job-lock contention remains `acquired=false`; startup callers warn and continue rather than wait.
- `locks/pending-image-prune.lock` — machine-global pending-image coordination lock: marker mutations take it shared (blocking), and a destructive image prune takes it exclusively across its marker refresh and image sweeps (`AcquirePendingImagePruneLock`).
- `locks/home-volume-write-<hash>.lock` — machine-global per-volume advisory write lock (`AcquireGlobalLockContext`, named by hashed volume name): serializes a keep merge writing a home volume with a writable `volume edit` session selecting the same volume, including across project slugs.

`RemoveHomeStateIf` removes the key's state directory (the state file, `pending-image.yaml`, and `clients/`) but never a lock; `claims/` is per-slug, outside the key dir, and is untouched. The per-key job lock is probed without creating its directory or file by `LivePendingImageJobKeys` (opens read-only; a missing file means no job holds it), while `TryAcquirePendingImageJobLock` creates the directory/file for real acquisitions such as startup recovery, eligibility, and disposition handoff. A dry-run prune takes no pending-image lock and probes job locks read-only; a mutating prune takes `pending-image-prune.lock` exclusively across its marker refresh and sweeps, then clears expired markers after releasing it by acquiring each key's job lock (through the non-blocking shared coordination attempt) followed by the shared coordination lock and home lock.

The project-VM creation lock that serializes `EnsureProjectVM` also lives under `<root>/locks/`, at `locks/<slug>/<agent>/ensure-vm.lock` — keyed per agent as well as slug, since agents of one project use separate VMs and must not serialize on each other's creation — so a prune cannot unlink the lock a concurrent creation holds. The same file is taken shared while an existing VM is started (`AcquireProjectVMLockShared`) and by `AcquireClientLease` until the client lease is created and locked, so an exclusive live-modify or destroy holder that counts active clients cannot race a new lease between its count and its mutation (`specs/vm/reconfig-decision.md`). It is taken exclusively by the live apply, by a writable `volume edit` session (from before its volume-lock wait through the commit, rechecking VM status under it), and by every path that destroys the VM: without waiting by a prune (`TryProjectVMLock`), by the purge's sandbox phase and by `sandbox remove` (both without waiting unless `--force`, which waits — a flock auto-releases when its holder exits, so the wait is bounded), and by `stop`/`kill` (always without waiting; a held lock fails the command with a retry hint). A destructive guard uses `CountActiveClientsChecked`, which returns an error for an unreadable clients directory or lease entry and defers rather than treating an incomplete count as zero. Each destroyer re-reads the VM's status under the lock and destroys through the identity-bound handle it resolved; see `specs/vm/lifecycle.md`, `specs/volumes/runtime-management-commands.md`. For a legacy agent-less VM, prune's key has no agent, so its lock is `locks/<slug>/ensure-vm.lock`; no starter takes that file, because the launcher always resolves a VM with an agent.

Because the lock now outlives the state directory, removal must itself take the home lock: `RemoveHomeStateIf(k, shouldRemove)` reads the current document, asks `shouldRemove`, and removes under the home lock (`withHomeLock`) directly, so a prune cannot delete the directory between a writer's read and its `atomicwrite` (which would recreate the directory and resurrect a just-pruned key). Legacy agent-less keys and `clients/` cleanup keep their current semantics, ordered inside the lock.

The guarded form is what makes pruning's state removal safe against a concurrently created resource. Prune decides from a snapshot of `msb` volumes taken *before* it sweeps, so a home volume created after that snapshot is invisible to the counts; removing the state from the stale counts alone would delete a state that (once the writer commits) names the new volume, orphaning it. Because the writer that creates a volume commits the state naming it inside the same home-lock transaction (and only after the volume exists), reading the document under that lock closes the race: prune keeps a state that names a home volume, and a state with no home volume yet is one the writer will recreate. The check is the document's content, not a re-listing of `msb` volumes, so the home lock is still never held across external `msb` I/O.

### Reentrancy fail-fast

A process-local set of currently-held lock paths is checked before flock; a second acquisition of the same path in the same process returns a descriptive error instead of deadlocking. This covers both recursive calls and two goroutines in one process. The guard applies to **blocking** acquires only: a non-blocking self-acquire still returns `ok=false` rather than an error, because it cannot deadlock and is the contention-deferral path callers rely on.

### Preview boundary

The execution mode lives at the session/CLI boundary (`options.Mode`, resolved by `runoptions.ResolveMode`), and the preview returns before `PrepareSandbox`, so that hub needs no dry-run gates. The full `--dry-run` contract lives in `specs/architecture/dry-run-preview.md`.

### API after this change

- Exported reads and paths (lock-free snapshots/path helpers, safe): `ReadState`, `ReadRootState`, `ReadPendingImage`, `PendingImages`, `PendingImagePath`, plus `ErrPendingImageNotFound`, `ErrPendingImagePruneInProgress`, and the `PendingImage` type/status constants (including `ReusedRef`).
- Exported mutations: `WithHomeState`, `RecoverHomeState`, `WithRootState`, `WithDestroyKeyLocks`, `RemoveHomeStateIf`, plus the pending-image sidecar APIs `WritePendingImage`, `UpdatePendingImage`, `UpdatePendingImageReusedRef`, `ClearPendingImage`, and `ClearExpiredPendingImage`.
- Exported lock/path APIs: `AcquireBootSetupLock` (per-key boot-setup lock), `AcquireImageBuildLock` (per-key build/load lock), `AcquirePendingImagePruneLock` (machine-global pending-image coordination lock), `TryAcquirePendingImageJobLock` (per-key background-job lock), `PendingImageJobLockKeys` (existing job-lock file keys for the prune snapshot), `LivePendingImageJobKeys` (read-only non-creating job-lock probe), and the path constants/helpers `ProjectVMLockDir`, `ProjectVMLockName`, `BootSetupLockName`, and `ImageBuildLockName`.
- `WithDestroyKeyLocks` is the multi-key transaction primitive: it holds the per-key project-VM and home locks for a set of `(slug, agent)` keys, taken sorted by `(slug, agent)` (project-VM before home within a key), and passes its closure a `*DestroyRegion` covering the locked keys. It takes no root lock itself; its purge caller takes these per-key locks outside the root lock and releases them before the root-locked volume phase. When a caller also holds the root lock, the global root → per-key ordering still applies. Every path holding both per-key locks (a live modify persisting state, and this destroy primitive) takes the project-VM lock before the home lock, so neither can deadlock against the other; a multi-key operation cannot be interleaved by a single-key state writer or VM creation. `DestroyRegion.RemoveHomeStateIf` removes a held key's state under those already-held locks and rejects keys the region did not lock; there is no exported under-lock state-removal function.
- Unexported: `writeState`, `writeRootState`, lock acquisition primitives.
- **No exported raw write path.** Test seeding uses the transaction API itself; a deliberately corrupt fixture is written as raw bytes with `os.WriteFile(filepath.Join(state.KeyDir(k), "state.yaml"), …)`.

### Edge cases

- Missing state file, `WithHomeState`: `exists=false`; the writer decides (create or skip).
- Missing root file, `WithRootState`: `fn` sees a zero `RootState` (there is no existence accessor).
- Present-but-corrupt file, `WithHomeState`: returns an error, writes nothing.
- Present-but-corrupt file, `RecoverHomeState`: hands `fn` an empty document; recovery rebuilds and repairs the file.
- Present-but-corrupt root file: `ReadRootState` wraps `ErrStateUnparsable` too — both documents share the sentinel — and `WithRootState` returns that error and never calls `fn`.
- Concurrent campaign holds the root lock: a non-blocking upgrade acquirer gets `ok=false` and retries next run.
- Double-lock in one process: descriptive error, not a deadlock.
- Lock directory deleted by a user: recreated on demand; flock identity is per-file and there are no cross-change holders.

## Atomic-write durability

`internal/atomicwrite.WriteFile` replaces a state or config file so a reader never sees a partial document and a crash cannot lose the latest one. The atomicity half (unique temp file, rename) is old; this contract covers the durability half and the error a caller sees when durability fails after the swap.

### Write sequence

`WriteFile(path, data)` (mode 0600; `WriteFileMode(path, data, perm)` sets `perm` exactly, regardless of the umask, for an edited user file that must keep its permissions):

1. Creates `path`'s directory tree (mode 0700) if missing, then flushes the parent of **every** directory it created, shallowest first. The leaf's parent alone is not enough: the entry naming a fresh `<slug>`/`<agent>` directory in its parent must be durable too, or a power loss can drop the tree the file lives in.
2. Writes a uniquely named `.basename.*` temp file in the destination directory and flushes it through `os.File.Sync` — `fsync` on Linux, the stronger `F_FULLFSYNC` on darwin. There is deliberately no weaker fallback.
3. Closes the temp file and renames it over `path` (last writer wins; unique names keep writers from colliding).
4. Flushes the destination directory, making the rename's directory entry durable.

The temp file is removed on every error path before step 4.

### Installed-write marker

Steps 1 and 4 fail only in situations (full disk, vanished directory) a test filesystem cannot force, so they run through the package's test seams.

An error from step 4 is raised **after** the rename already put the new content at `path`. `WriteFile` wraps it with the sentinel `atomicwrite.ErrInstalled`, so the caller can tell it apart from a failure before the swap. The `state` package surfaces this as `state.WriteInstalled(err) bool`, recognized through the wrapping the state writer adds.

### Caller rule

Every error before step 4 leaves the destination untouched; an `ErrInstalled` error means the on-disk document is the new one and only its durability is unproven.

A caller that cleans up external resources after a failed state write — the home-volume callers in `volume` (`ApplyHomeAction`, `volumeOp`, `EnsureNewHome`), which would otherwise delete the freshly created volume — **must not** roll back when `state.WriteInstalled` is true. Deleting the volume then would leave the just-installed state pointing at a removed volume. `Manager.cleanupUncommittedVolume` is the single implementation of that check for the volume paths.

The error is still returned (durability was not proven); only the destructive rollback is suppressed. Post-commit best-effort steps skipped on that path (retiring a spent adoption claim, removing the old volume) are safe to skip: the old volume and a stale claim are harmless.

Limit: only the parents of newly created directories are flushed; pre-existing ancestors are not re-flushed, and durability is not verified by a read-back after the syncs.
