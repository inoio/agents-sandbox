---
description: 'Contract for agents-sandbox''s microsandbox management surface — volume/image/sandbox inspection, image and sandbox removal, sandbox disk compaction, a bounded `sandbox copy` host↔project-VM file transfer, a top-level `df` plus a `storage` group alias, and uniform `-q`/`--format json`/`--yes`/`--older-than` conventions — deliberately bounded, not a mirror of msb''s lifecycle, data-portability, registry, cloud, or self-install surface.'
read_if: 'Volume/image/sandbox inspection, removal, disk-compaction, and the bounded host↔project-VM file-transfer (`sandbox copy`/`cp`) commands, the `df`/`storage` accounting commands, prune confirmation/format flags, or command-surface consistency conventions.'
---

# Runtime management commands

## Intent

agents-sandbox owns its microsandbox runtime in a private home (`$MSB_HOME`, `specs/volumes/runtime-home-decoupling.md`) and no
longer installs or advertises a user-facing `msb`. That removes the user's only way to inspect and clean up the runtime's
own objects (volumes, images, sandboxes) with msb's own tooling; the `volume remove` command is the first piece of the
replacement.

This spec defines the rest of the **management** surface agents-sandbox provides so a user can inspect and reclaim its
runtime objects without an `msb` binary: object inspection, object removal, storage accounting, uniform prune
controls, and a bounded host↔project-VM file transfer. It is a deliberately bounded slice of msb's CLI — not a front-end to msb, and not a mirror of its lifecycle or
portability features.

## Goals

- Provide read-only inspection of the objects agents-sandbox manages: home
  volumes, cached runner images, and project sandboxes/VMs.
- Provide explicit removal of volumes and images by name.
- Provide opt-in compaction of project VM disks.
- Provide a bounded, cwd-scoped transfer of a single file between the host and the current checkout's project VM.
- Provide storage accounting over the private home (a `df` equivalent) and a
  `storage` command group.
- Make the listing/prune surface consistent: machine-readable output, quiet
  names-only output, non-interactive confirmation, and a uniform age flag.
- Keep all behavior scoped to the private runtime home and agents-sandbox's
  per-project/per-agent model.

## Non-goals

- Reproducing msb's full sandbox lifecycle (`create`/`start`/`restart`/`pause`/
  `resume`/`wait`), command execution (`exec`/`logs`/`metrics`), or arbitrary
  sandbox management. agents-sandbox's VMs are derived from a project + agent,
  not created ad hoc.
- Data-portability commands (`image pull`/`load`/`save`).
- Registry-credential management (`registry`/`registries`).
- Any cloud-backend surface (`context`) or msb self-management
  (`self`/`install`/`uninstall`/`downgrade`).
- Forks, snapshots, or SSH.

## Constraints

- Private runtime home: every command operates on `$MSB_HOME` and the
  agents-sandbox state roots, never on a user's `~/.microsandbox`.
- Project-scoped identity: sandbox/volume/image identity is derived from project
  slug, agent, and the recorded state, not arbitrary user-chosen names, except
  where an object is addressed by its own name for a by-name operation
  (`volume remove`, `image remove`).
- Target platforms: Linux (KVM) and macOS (Apple Silicon).
- Follow the existing command conventions: Cobra groups with aliases, the tree
  annotations (`also: sandbox X`), and `termio` for all output.

## Command surface contract

`volume`:

- `volume list` — table default; `-q/--quiet` (names only), `--format json`.
- `volume inspect <name>` — name, kind, host path (`Path()`), quota, used,
  capacity, disk format, disk fstype, labels, creation time.
- `volume remove <name>...` (`rm`) — by-name deletion with the fail-closed
  ownership guard (project state references, adoption claims, and malformed
  claims) and `-f/--force`; confirms under `--yes`. A volume whose only owners
  are retained-replacement records is not refused — naming it is the
  documented release of that record — and removing it clears the records that
  name it (best-effort: a failed clear only warns); the guard still refuses a
  volume that a state references as its home beside the retention, so a
  recorded home is never silently orphaned. `volume remove`, a volume op's
  `--rm` removal, and the purge's volume phase all remove through one
  `volume.RemoveVolume` path that releases every retained record naming the
  removed volume.
- `volume prune` — orphaned home volumes: a home volume whose key has no kept VM, no project state references it, and no
  adoption claim (including a malformed claim) names it or retains it as a failed edit's replacement, reclaimed once older than `--older-than` (gated on the volume's own creation time, so a
  volume ages out even when its slug has no VM). All ownership consumers (candidates, `volume prune`, purge, `volume remove`) classify through one `volume.VolumeOwnership` snapshot; a retained replacement is its own owner kind
  (`OwnerRetainedReplacement`, scoped by its key, so purging its project reclaims it like any other volume). It never
  removes the volume a project's state or an adoption claim records, so a whole project's volumes go only through the purge path, and neither the safe-tier state sweep nor the purge's step-5 state predicate drops a state that names a kept
  volume — a settled or recovered home, or a retained replacement whose volume still exists. The purge drops a state
  only once every home volume it records was removed in the same run, while a retained replacement record whose volume
  no longer exists does not keep the state.
- `volume create` — excluded: home volumes come from the runner image via
  `volume migrate`/`reset`/`edit`; a raw create would bypass that model.
- `volume migrate`/`reset`/`edit` — create, prefill, and commit a replacement volume; a pre-commit failure (the create,
  the prefill, or — for `edit` — the login-shell start check) removes the replacement and leaves the previously recorded
  volume untouched. `volume edit` resolves and start-checks the login shell in a separate throwaway sandbox with no
  volume mounted, so a login profile cannot modify either the selected source or the replacement before the operator
  has a terminal. The check is a start check, not a gate: its exit status is only logged, because some login profiles
  legitimately fail `-c true` outside an interactive shell. Any check error (a timeout, a dropped request, a transport
  failure, or a result-less answer) is a pre-start failure: nothing could have reached the volumes, so the replacement
  is removed. A shell path beneath `/src` or `/dst`, or one containing a `..` element, is never used for the session,
  because those mount points are replaced by volumes and a `..` can traverse a volume-provided symlink; the edit falls
  back to `/bin/sh` instead of running a volume-provided executable. Beyond that, the check is lexical: an image symlink
  that resolves into a mount is not detected, so a custom base must not configure one. A non-dry-run `volume edit`
  refuses without an operator terminal, before creating the replacement: no interactive session could run. The
  operation holds the key's exclusive project-VM lock and then the selected source volume's per-volume advisory write
  lock for its whole run, including the interactive session, rechecking that no project VM is active under the
  project-VM lock before waiting for the volume lock; a concurrent keep merge or edit waits for the edit to finish
  instead of racing saves in `/src`, and a keep merge that recreated or started the project VM while the edit waited
  is refused rather than mutating a mounted home. A non-dry-run `volume migrate` or `volume reset` also holds the key's
  exclusive project-VM lock from before its active-VM check through the commit, so a concurrent keep merge or VM
  creation serializes with it instead of letting it commit a different home volume while the launch works on the old
  one; `replaceHome` already holds the lock when it calls the reset. `--dry-run` takes no lock. The refusal
  comes before any preparation that changes state — the retirement of a legacy VM or the agent-version record — so
  it leaves project identity and VM ownership untouched. `volume edit --dry-run` points
  the same command at the dry-run path, which creates nothing, writes no state, and needs no terminal; when a retained
  replacement would be reused by `volume edit`, the preview names the reuse instead of a fresh create. A session that exits with status 0
  is not yet verified: the attach result carries no interactivity signal, so a login profile can exit 0 during startup,
  before the operator reaches a prompt. The edit therefore asks the operator to confirm recording the replacement (and,
  with `--rm`, removing the selected source mounted at `/src`) after a clean exit; the prompt defaults to no and
  `--yes` answers it. Only a confirmed clean exit commits and applies `--rm`. A declined or failed confirmation, a
  non-zero shell exit, or a dropped attach is an unverified transfer: the replacement is kept, reported like a dropped
  attach, and not activated. A commit refusal after an edit session keeps the replacement and reports
  it, because the session may have moved its only copy of the files; the currently recorded
  volume — which may be a third volume another writer recorded meanwhile — stays recorded. This applies to `edit` only,
  whose session can write the replacement, not to `migrate`/`reset`. A final state write that installed the replacement
  but failed to make the rename durable (`state.WriteInstalled`) leaves the replacement recorded and kept and returns
  the raw error; the previously recorded volume is no longer recorded.
  A kept replacement is **retained**: `volumeOp` records it in the project state's `retained_home_volumes` list (not
  as `home_volume`, so the record never makes it the project's home, and the recorded home is never recorded as
  retained). Each failed edit appends its own kept volume,
  so a second or overlapping failed edit never drops an earlier record; every wholesale state rewrite
  (`EnsureNewHome` and the recovery/rebuild path) carries the list forward. The ownership snapshot carries each
  record as its own owner kind so `volume prune` never reclaims it at any age, and both preserved-replacement errors
  name how to release it (`agents-sandbox volume remove <name>` — allowed without `--force` when the retention is the
  only owner, and clearing only the record naming that volume; a failed record write warns that prune may reclaim the
  volume instead of swallowing the error). Recovering it spends only that volume's record: a retried `volume edit`
  reuses the most recently recorded retained replacement that still resolves (stale records naming gone volumes are
  cleared with a warning only on the real path; a dry run writes no state), without prefilling or chowning the reused
  volume so its existing files stay byte for byte unchanged, and tells the user it is leaving them unchanged; a
  retained volume is never reused when it is the operation's source or the recorded home — that edit creates a fresh
  replacement. The retention also records the seed image's canonical home manifest for a fresh replacement;
  reusing a retained replacement commits that seed manifest as `HomeManifest` rather than the current image's
  manifest and marks `HomeState.PendingHomeSync`, so files only in a rebuilt image are not marked synchronized and
  the next normal launch's keep merge still treats them as new even though the digest already matches the current
  image. When the seed baseline is unknown (an older retained record or an image without a manifest), the reused
  replacement records an empty `HomeManifest` with the same pending sync. The commit that records a reused volume as
  the home clears that record and its seed manifest entry and leaves other retained records intact; any failure after
  the reuse never removes the reused volume.
  Only `volume edit` reuses a retained replacement — `migrate` and `reset` always create a fresh replacement and
  leave the retained records protecting their volumes. `--rm` removes the source through the shared removal path
  (releasing its retention records) and never removes the volume the operation just committed. A replacement name
  another volume already takes fails the operation (before the session, for every volume op) with an error that names
  exactly how to discard it (`agents-sandbox volume remove <name>`), so a retry can deliberately replace a kept volume
  instead of failing blind.

`image`:

- `image list` — table default; `-q/--quiet` (references only), `--format json`.
- `image inspect <ref>` — manifest/layers/config; reuse the existing
  `image.inspect` path plus `msb.Image.Inspect` (already used for digest
  resolution).
- `image remove <ref>...` (`rm`) — by-reference deletion; a non-runner reference
  is a hard ownership refusal that `--force` does not override, and an in-use
  runner image is refused by the reference guard unless `-f/--force`, naming the
  referencing projects.
- `image prune` — the launcher keeps what the liveness rules retain
  (`../vm/lifecycle.md`), and the native image-data prune that follows
  runs only when it cannot remove a retained runner ref; it removes no VM, so it retires no key and a stale
  VM's image is kept from the launcher's removals until `prune` reclaims
  the VM. Supports `--yes`, `--format json`, and `-q`. Its Docker-image
  pass honors `--older-than`, is previewed by `--dry-run`, and reports each
  as a `docker-image` detail; an msb image's `stale_for_seconds` is
  populated from its last use (falling back to its creation time).
- `image pull`/`load`/`save` — excluded: runner images are built, not moved.

`sandbox`:

- `sandbox list`, `sandbox run`, `sandbox shell`, `sandbox stop`, `sandbox kill`
  exist. Here `-f/--force` is a remove-state toggle, not a guard override: on an
  inactive VM (`Created`/`Stopped`/`Crashed`) it skips the stop/kill and removes
  the persisted state, and `--dry-run` removes nothing (#161). Stop and kill
  hold the key's project-VM lock, taken without waiting, across the lookup and
  the action, so a VM being created or started elsewhere fails the command with
  a retry hint — no `--force` suggestion, since their `--force` never waits —
  instead of being stopped or removed mid-start; the flock
  auto-releases when its holder exits, so the contention is always transient. A
  dry run mutates nothing and takes no lock.
- `sandbox inspect <name>` — status, image, labels, mounts, resources, `ID`, and
  backend kind.
- `sandbox remove <name>` (`rm`) — remove an agents-sandbox project VM by name;
  refuses a running VM unless `-f/--force` (stops it first). A name-shape
  classification guard gates the name: a legacy `agents-sandbox-vm-*` name is
  accepted, and otherwise the name must not parse as a task sandbox. `--force`
  widens it to a task sandbox, so a maintenance sweep can reclaim a
  prefill/copy/edit worker whose run never cleaned it up; no force remains
  project-only, and a name in neither shape is refused even with `--force`. A
  project VM's destroy happens under the VM key's project-VM lock
  (`specs/state/state-model.md`), taken after the confirmation — without
  waiting unless `--force`, so a VM being created or started elsewhere fails
  with a retry hint, while `--force` waits for the lock (a flock auto-releases
  when its holder exits). The lock key comes from the sandbox's labels — the
  same key the startup path locks — falling back to the name parse only for a
  sandbox without labels; a config read that fails for a name whose
  legacy-prefix and whole-name parses disagree refuses the removal instead of
  guessing a key the startup path never locks. Under the lock the VM's status
  is read again — the confirmation prompt can outlast the earlier check — so a
  VM that started while the prompt was open is refused unless `--force`, and
  one that vanished is already gone. The stop and the removal go through the
  handle the earlier read resolved, whose identity-bearing operations fail
  closed with a replaced refusal when the name now refers to a different
  sandbox. A task sandbox takes no lock — it holds no project state to
  serialize. The guard is a name-shape classification, not artifact ownership:
  the sandbox and volume/image name parsers overlap by design, and the runtime
  lookup, which finds no sandbox under a volume or image name, is what keeps
  one safe (see
  `specs/identity/artifact-naming.md`). It does **not** drop the persisted state, so the
  recorded home volume survives and the next run recreates the VM against it.
  With `--purge [<target>]` it becomes the project-removal path (same engine as
  `prune --purge`, see below): the optional target is a slug or a `<slug>-<agent>`
  key, defaulting to the cwd, and the project's state, home volumes, runner images
  and sandboxes are removed after a single confirmation; a running sandbox fails
  fast until `--force`.
- `sandbox compact [name]` — merge the oldest sealed copy-on-write disk layers of
  every project VM's disks (or only the named one), briefly pausing a running VM.
  Opt-in only: it never runs on the automatic prune path, and named volumes such
  as the home volume are never compacted. Flags: `--dry-run`, `--disk` (one guest
  mount, mutually exclusive with `--root-only`), `--root-only`, `--layers` (the
  oldest N sealed layers, minimum 2; default all), `-q/--quiet` (suppresses stdout),
  and `--format json`.
- `sandbox copy`/`cp <src> <dst>` — transfer a single file between the host and
  the current checkout's project VM, either direction. Exactly one operand is a host
  path and the other a `vm:<guest-path>` (an absolute path inside the VM); both `vm:`
  or neither is an error. The VM is the cwd checkout's project VM (resolved like
  `sandbox stop`/`kill`) and must be **running** — cp never boots a stopped VM,
  naming `run`/`shell` in the error. Identity resolution matches `stop`/`kill`;
  legacy pre-split state is not migrated, and the transfer itself is not
  destructive, so there is no confirmation, no reference guard, and `--dry-run` is
  not meaningful. A
  nested guest destination's parent directory is created before the copy. A host→VM
  copy whose guest destination resolves to the same host file through the managed
  `/workspace` bind or a configured read-write bind mount is refused rather than
  attempted — those are host-backed, so the SDK would truncate the source before
  reading it. A readonly or non-host-backed (named/tmpfs/disk) mount is excluded, and
  a mount-read failure still leaves the static `/workspace` guard in place. `-q/--quiet`
  suppresses the transfer line; `--format json` reports the copied item (vm, direction,
  source, destination). VM↔VM transfer, directory transfer, and addressing a
  named/arbitrary VM are out of scope.
- `sandbox start`/`restart`/`exec`/`logs`/`metrics`/`pause`/`resume`/`wait` —
  excluded: lifecycle/exec surface agents-sandbox does not expose.
- `sandbox modify`/`fork`/`snap`/`ssh`/`install` — excluded: no fit for the
  project-VM model (reconfiguration flows through reprovision, not `msb modify`).

`prune` (batch; also `storage prune`):

- **Safe tier only.** Reclaims stale project VMs, runner-image refs and native
  image data, dangling Docker images, runtime RAM, and stale internal state (a
  `state.yaml` recording no home volume, unheld `claims/*.claim`, stale
  `clients/*.lock` leases, and empty slug subtrees — an emptied `clients/` and
  agent dir as well as the slug dir). A Docker image still in use is an expected
  skip: an explicit `prune` warns about the conflict, while auto-prune logs it
  verbosely. It **never removes a home volume** or
  the state that points at a surviving one — a state recording a home volume and
  root-state adoption claims are reclaimed only by
  `prune --purge`/`sandbox remove --purge` — so `prune --yes` cannot destroy
  agent state. `locks/` is deliberately excluded.
- **Lists retired projects, never deletes them.** A project is retired when it
  has no kept sandbox (no running VM and no inactive VM within the age, task
  sandboxes not counting) and its newest activity — VM `UpdatedAt`, newest home
  volume `CreatedAt`, newest image `LastUsedAt`/`CreatedAt`, newest state-file
  mtime — is older than `--older-than`. Batch `prune` reports them as a read-only
  `retired_projects` section with a hint to purge. Candidates come from the
  artifact union (state dirs, volume names, image refs, sandbox identities, root
  adoption claims), so a state-less slug with a leftover volume still surfaces;
  foreign artifacts are ignored. Attribution follows ownership, not names: a home
  volume is attributed to the state keys that reference it and to the checkout of
  any adoption claim that names it, so a legacy-named volume a checkout adopted —
  even a lost-state adoption whose only record is the claim — surfaces as that
  checkout (the identity whose purge can remove it), never as the now-ownerless
  legacy slug, and only a volume with neither pointer surfaces under its name; a
  root-state adoption claim likewise surfaces its owning checkout.
- **`prune --purge [<target>]` and `sandbox remove --purge [<target>]` share one
  engine.** They remove one project's artifacts — sandboxes (a running one
  stopped first under `--force`), home volumes, runner images, state files,
  claims and root adoption claims — in an order that never orphans a volume or
  drops the last pointer to one; a volume that fails to remove keeps its state
  file. The project VMs are destroyed in their own phase, each under its key's
  project-VM lock (`specs/state/state-model.md`). Every planned key is locked,
  not only those with a listed sandbox: a creation loads the key's runner image
  and home volume before its VM exists, and a recreation removes the old VM
  before it creates the new one.
  The classification the destroy trusts is recorded at plan
  time, each planned sandbox's key and kind read from its labels then; a
  sandbox whose labels cannot be read and whose name is ambiguous between the
  legacy and prefix-free schemes refuses the whole plan rather than caching a
  name-fallback guess that could later route a project VM onto the unlocked
  task path. Per key the locks go project-VM before home, over the keys
  in their stable order, the sequence the state package's own multi-key
  acquisition takes, so the purge can never deadlock against a live modify
  holding the same key's project-VM lock while it takes the home lock. Every
  lock of the purge is taken before any status is re-read or anything is
  deleted, so a refusal leaves even the safe-tier stale state in place, and
  the locks are all released before the volume phase takes the root lock, so
  the fixed lock order root → per-key holds. The two locks take the `--force`
  policy differently: the per-key home locks are blocking and wait in either
  mode — a held home lock delays the purge rather than failing it — while the
  project-VM lock is taken without waiting without `--force` and contention
  fails the whole purge with the VM named (the hint names `--force`, which
  does wait here) — a purge that reports completion must be complete; with
  `--force` the purge waits for the project-VM lock, announcing the wait.
  Under the locks each planned VM is looked up again (the
  plan's snapshot predates the confirmation prompt): a VM already removed is
  skipped, and one that started by then is refused unless `--force`; one whose
  ID differs from the ID the plan recorded is a replacement the user never
  confirmed and is refused whatever the force — Execute resolves the names
  only after the prompt, so only the plan-time ID tells the replacement from
  the planned VM. The destroy goes through the identity-bound handle the plan
  resolved, so a VM replaced under the same name fails closed instead of being
  adopted. A project VM
  in the purge's scope that the plan does not list — created since, or recreated
  under another name — refuses the purge likewise. The stop a forced purge makes
  under the locks is bounded (`options.SandboxStopTimeout`), as are those of
  `sandbox remove` and `stop`, so a VM that ignores the shutdown cannot pin its
  lock. A VM
  whose destroy fails aborts the later phases — its runner image and its home
  volume survive with it — while a failure in those later phases still joins
  per artifact. The guarantee covers the locked phase only; one boundary stays
  open: the locks are released before the
  volume phase, so a session that starts creating the VM in that window races
  the purge and loses its freshly created VM's volume and state; closing it
  would hold the per-key locks across the root-locked volume phase, which the
  fixed lock order forbids. Task sandboxes take no lock of their own, and
  one replaced since the plan is refused like a VM. Home-volume and
  adoption-claim ownership is not the name's alone: a state adopted by 0.6–0.8
  points at a volume whose name still embeds the legacy slug, and a root-state
  adoption claim records the checkout that owns a lost-state volume. A volume is therefore removed when its name parses into the
  target, a state key in the target references it, or an in-target checkout holds
  its adoption claim, and is refused (with a warning) when an out-of-target state
  key or checkout still owns it — so purging a legacy slug can never delete
  another checkout's saved home, and purging a checkout reclaims the
  legacy-named volume its state points at. Ownership is re-derived at execution
  under the launcher-global root lock — the lock claim changes serialize on — so
  a volume another checkout claims while the confirmation prompt is open is
  refused rather than deleted. An adoption claim is owned by its
  `checkout_slug`, so purging a checkout retires its own claims while purging a
  legacy slug leaves a live checkout's claim intact; a claim is dropped only once
  its volume was removed or found absent, so a volume that survives a failed
  removal keeps its owner record. `<target>` is a slug (whole
  project) or `<slug>-<agent>` (one key); an omitted target resolves the cwd (an
  error outside a checkout). The age gate is bypassed: `prune --purge` takes
  `--dry-run`/`--format json`/`--yes`, while `sandbox remove --purge` confirms and
  honors `--yes`; both honor `--force` to stop a running sandbox first.
- `--older-than` must be positive: a non-positive value is rejected.

`storage` / `df`:

- `df` — msb-shaped storage table; `--verbose` item blocks and host paths;
  `--format json` msb-shaped report; `-q` category labels only.
- `storage df` / `storage prune` — aliases of the top-level `df`
  (`also: storage df`) and `prune` (`also: storage prune`); both also remain
  top-level.

Out of scope (explicit): `registry`/`registries`, `context`/`ctx`, `self`/
`doctor`/`update`/`downgrade`/`uninstall`.
Runtime-RAM pruning enriches the top-level `prune` rather than adding a command
(#156): a fourth phase calls microsandbox's `PruneStorage` over branch/snapshot
memory backings under the same `--older-than` threshold (converted to whole
seconds; a non-positive age means no age filter), honors `--dry-run` through the
runtime's own flag, and joins a failure into the aggregate error. The native
image-prune report's `SkippedInUse` and `BytesReclaimed` are surfaced in both the
human output and `--format json`; unknown byte counts stay unknown (`-` / `null`),
never `0`.

## Cross-cutting conventions

- **Listing**: every list supports `-q/--quiet` and `--format json`; human tables
  remain the default. Identifiers mode writes through `termio.UI.Print`, which
  bypasses the global `--quiet` stdout suppression, so `-q` still emits
  identifiers. JSON renders an empty list as `[]`, never `null`. `--format json`
  with `--quiet`, or any `--format` other than `json`, is an error ("mutually
  exclusive" / "unsupported format").
- **Inspection output**: the shared output mode applies to a single object too —
  `-q/--quiet` prints the object's identifier (volume name, image reference, or
  sandbox name) and nothing else. Inspect identity/size fields are
  presentation-oriented human strings (matching the list JSON), nullable fields
  render as `-`, and collections (env/cmd/entrypoint/layers/mounts) render as
  arrays. Per-volume usage is exposed in `volume inspect` only; `volume list`
  stays cheap (no per-object stat).
- **Destructive**: every removal/prune supports `--yes` to authorize
  non-interactively, and every removal exposes `-f/--force` to override its
  reference/in-use/running-state guard. `--force` overrides those guards;
  ownership/scope guards (only agents-sandbox project VMs / runner images) are
  hard and not `--force`-overridable. `--yes` skips a confirmation prompt —
  distinct from `--force`, and they may coexist. Every removal command prompts
  (including `volume remove`), and the guard runs before the prompt so a refusal
  fails fast. A declined prompt returns the `termio.ErrCancelled` sentinel; a
  non-interactive invocation without `--yes` fails fast with
  `termio.ErrConfirmationRequired` and never parks on stdin. Removal `--force`
  flags bind with `BoolVarP` so the closure variable updates (`BoolP` parses the
  flag but leaves that variable false). Home-volume deletion is confirmation-gated:
  it is reachable only from `volume prune`, `prune --purge`, and
  `sandbox remove --purge`, never from auto-prune or the batch `prune`.
- **Age threshold**: `--older-than` is the canonical flag (msb's spelling),
  defaulting to `7d` and parsed with `viperconfig.ParseHumanDuration`.
- **Prune report**: `prune` and each group `prune` support `--format json` and
  `-q`. The JSON object carries the per-group counts (`sandboxes`, `volumes`,
  `images`, `docker_images`), a `dry_run` flag, and a `details` array of
  `type`/`name`/`slug`/`digest`/`stale_for_seconds` entries; each group prune's
  object carries only its own counts plus `dry_run`/`details`. The full `prune`
  report also carries a `retired_projects` string array, and a reclaimed Docker
  image is reported as a `docker-image` detail. The runtime-memory phase
  contributes `runtime_memory_entries` (each with `path`/`kind`/`logical_bytes`/
  `allocated_bytes`/`state`/`error`, an unmeasured byte count as `null`) and
  `runtime_truncated`; the explicit `prune`'s human output warns for each backing
  whose `error` is set and notes a truncated listing, and a per-entry error joins
  the aggregate prune error ("warn and join") while the report is rendered first.
  The shared `AutoPrune` summary stays totals-only. The report is
  rendered before an error is returned: a prune whose per-group errors are joined
  (top-level `prune` and `AutoPrune`) still reports what it removed first
  ("summary, then error"). Output mode and flag validation (`--format`/`--quiet`
  mutex) run before the confirmation prompt so bad flags fail fast rather than
  being masked by a non-interactive `ErrConfirmationRequired`.
- **Storage accounting**: `df` mirrors microsandbox's own `msb df` rather than
  inventing a format. `StorageUsage` supplies the categories microsandbox owns
  (images, snapshots, branch memory, snapshot memory, sandboxes, volumes) with
  nil counters meaning *unknown*, never zero; a `runtime` category walks the
  private home's `bin`/`lib` for the runtime/FFI artifacts and leaves its `in_use`
  nil. The human table is `TYPE COUNT IN USE LOGICAL SIZE RECLAIMABLE` in msb's
  category order, `-` for unknown, with a non-verbose footer reading
  `logical sizes are apparent file lengths; sparse files occupy less actual disk. '-' means unknown. use --verbose for details.`
  and `--verbose` item blocks per category. Both the footer and the verbose lead
  explain that the column is the apparent file length, not on-disk use: sparse
  disks make a sandbox's logical size much larger than the blocks it occupies,
  and the per-item `Allocated` line (and JSON) carries the actual figure. The `--format json` object is keyed by category
  (`images`, `snapshots`, `branch_memory`, `snapshot_memory`, `sandboxes`,
  `volumes`) with msb's per-category fields (`count`, `in_use`, `logical_bytes`,
  `allocated_bytes`, `reclaimable_logical_bytes`, `items`, `notes`) plus
  top-level `notes` and an extra `runtime` key; unknown counters are `null` and
  `items` is always present (`[]`). Deviations from msb: the extra `runtime`
  category, graceful degradation instead of erroring on `ErrUnsupportedOperation`
  (the note is surfaced on non-verbose output so an all-`-` table is explained),
  and the global `-q` printing category display labels. `--verbose` affects only
  the human render; JSON always includes `items`. The host-side buildkit cache
  and host Docker's store are not part of this seam (the buildkit cache is a
  named msb volume already covered by the `volumes` category).
- **Tree**: new subcommands carry the `also: sandbox X` annotation and aliases
  consistent with the existing tree.
- **Guards are fail-closed**: an unreadable or corrupt project state file blocks
  a guarded removal unless `--force` is given.
