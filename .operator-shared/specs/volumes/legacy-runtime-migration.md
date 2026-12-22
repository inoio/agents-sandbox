---
description: 'Contract for carrying legacy `~/.microsandbox` home volumes into the private runtime home — the opt-in copy offer, ambiguous-state handling, host-side copy mechanics, the `migrations.runtime_home` registry, and the post-migration legacy-runtime notice.'
read_if: 'The legacy home-volume copy prompt or its persisted migration state; a copy that stalls, excludes a volume, or resumes after a crash; `volume remove --force` for an unclear private copy; the post-migration legacy-runtime notice; or `runtimemigration`/`migrations.runtime_home`.'
---

# Legacy runtime migration

The runtime-home decoupling contract lives in [runtime-home-decoupling.md](runtime-home-decoupling.md); this file owns
the one-time campaign that carries legacy home volumes into the private home, the state it persists, and the notice
that follows.

## Opt-in copy of legacy home volumes

- Offered via a prompt (no dedicated subcommand). Offered on every interactive
  session start (`run`/`shell`) while the offer is both *necessary* and
  *undismissed*. Not offered on unrelated runtime-touching commands (`list`,
  `prune`, `volume`, `image`, ...): the offer only matters where a home volume is
  about to be used.
- The choice is **mandatory**: **copy**, **start fresh**/**dismiss**, or
  **quit**. There is no "decide later". The session cannot proceed with the
  decision unmade, because proceeding resolves the home volume and would
  overwrite the project's recorded reference before the old data could be copied.
  Quitting the prompt (or a prompt failure) aborts the session without a decision
  and re-offers next time.
- The opt-out option is worded **"Start fresh"** only when the migration is
  `pending` and no private volume of unclear status is present; otherwise it is
  **"Dismiss"**, because it also removes those unclear volumes (below).
- Copies **all** necessary legacy home volumes in one acceptance (the offer is
  global, not per project). Names are preserved, so the existing
  project → volume mapping in `~/.local/state` resolves unchanged in the private
  home.

### Ambiguous state: present private volumes of unclear status

- A legacy-named volume can only exist in the private home because the campaign
  copied it (fresh homes are timestamped), and a campaign only creates it under
  `status: copying`. So a legacy-named private volume observed while the
  migration is `pending` means the registry entry was lost (e.g. root `state.yaml`
  deleted), and its contents — complete or a partial — cannot be trusted.
- When such a volume exists, the offer says so (the prompt names the situation and
  the count) and shows **two** copy/dismiss outcomes:
  - **Copy the missing volumes; dismiss the existing private volumes from the
    migration** — copies only the absent legacy targets; each present private
    volume is recorded as **kept** and left untouched (never re-copied, never
    asked about again). Terminal: `completed`.
  - **Dismiss** — removes every unclear private volume, then records `dismissed`.
- The prompt also tells the user they can **quit** and clean up manually: remove
  the private copies they want fully re-migrated with
  `agents-sandbox volume remove --force <name>` (the copy is still owned by a
  project state or adoption claim, so `--force` is required), then run again to
  re-copy them; keep the copies they do not want migrated.
- The above describes the **pending** state only. While a campaign is already
  `copying`, a present-unaccounted private volume is an unambiguous interrupted
  partial (see "Crash safety"), not a lost-registry ambiguity: resuming the copy
  discards and re-copies it. The offer therefore words the copy option as a
  **resume** ("Resume the copy — discard and re-copy the interrupted volumes, then
  copy the rest") and its notice says those volumes will be re-copied; it must not
  show the pending ambiguous-state "left untouched" promise or the
  `volume remove --force` cleanup instructions, which would misstate what the
  resume does.
- Never copies binaries, `libkrunfw`, the FFI cache, the runtime database, VM
  records, or image caches — those are re-provisioned/rebuildable. The buildkit
  cache volume (`agents-sandbox-buildkit-cache`) is likewise excluded.
- The copy is a host-side byte copy: locate the source directory, copy into a
  volume created in our private home. No shell-out to any `msb`, and no throwaway
  VM — a foreign home's volume cannot be mounted by our runtime anyway.
- Source selection is by name, not by our per-project state: any directory under
  `~/.microsandbox/volumes/` matching `agents-sandbox-home-*` that is absent from
  the private home (`runtime.LegacyHome()` resolves the legacy home, `~/.microsandbox`).
  No layout guessing beyond this convention.
- Failure scope governs exclusion (see also the "no unusable partial" invariant
  under "Host-side copy mechanics"):
  - A **volume-scoped** failure (source unreadable, a file's permission denied,
    ENOSPC, or a chmod/copy error on one volume) is recoverable: the volume's
    partial destination is removed, the volume is **excluded** from the campaign,
    the remaining volumes are copied, and the campaign can still reach
    `completed`. The legacy source is never written, so an exclusion costs only
    that volume's data. At finalization the campaign warns, naming the volumes it
    could not copy.
  - A **campaign-scoped** failure (writing `state.yaml`, taking the lock, or
    listing the homes) aborts the session and leaves the campaign open
    (`copying`) to resume next time. A campaign-scoped failure aborts rather than
    excluding the volume, because it cannot guarantee the partial destination was
    removed.
- A clean break (user chooses "Start fresh"/"Dismiss") is recorded as the
  dismissal: the legacy volumes remain, so without a persisted decision the offer
  would keep returning.
- `--yes` and non-interactive runs never accept the copy and cannot make the
  decision, so while the migration has volumes to copy or unclear volumes present
  and is undismissed they **block before starting a fresh home** (returning
  `runtimemigration.ErrMigrationPending`), printing
  guidance to run an interactive `run`/`shell` once or clean up with
  `agents-sandbox volume remove`. `--yes` is treated as non-interactive for this
  offer, matching the precedent that `--yes` does not auto-select the (now
  removed) runtime recovery action. A multi-gigabyte copy must never be triggered
  implicitly, and the recorded reference must never be silently overwritten.

## Host-side copy mechanics

- The copy runs as the invoking user and does **not** chown on the host. A host
  `chown` would require root and a host `dev` user and is impossible on macOS, so
  it cannot be the mechanism here.
- This aligns with the rest of the design: the runner image creates `dev` with
  the **host's** uid/gid (`USER_UID`/`USER_GID` build args fed from
  `os.Getuid()`/`os.Getgid()` in `internal/sandbox/image`), so host-owned files
  and in-VM `dev` share a uid — the same reason the `/workspace` bind mount needs
  no chown. The home volume is mounted without an `Owner` override
  (`internal/sandbox/vm`), so the guest owner presented for host files comes from
  the runtime's mount default (stat-virtualization overlay / fallback owner).
- **Verified manually (2026-10-16):** this presentation does make a copied
  volume readable and writable as `dev` end-to-end, so no ownership-mapping step
  is needed (see [Verification](runtime-home-decoupling.md#verification); a single successful KVM run, not an automated
  proof). The `chown -R dev:dev` in the throwaway-VM copy path
  (`internal/sandbox/volume/volume.go`) is a **guest-side** normalization to
  `dev` after a guest-side copy — consistent with `dev` being the owner, not
  evidence of a host→guest translation.
- A recursive copy preserves file mode and modification time; symlinks are
  recreated as symlinks, never followed.
- **No unusable partial (invariant):** the home resolver (`ResolveHomeVolume`)
  adopts any present private volume whose name matches a project's recorded home,
  so the migration must never leave a private volume under a migration-target name
  that is neither a finished copy nor a deliberate keep. Concretely:
  - An **automated** exclusion (a copy failure) is recorded in `excluded` **only
    after** the partial destination is confirmed removed; if removal fails, the
    campaign aborts (campaign-scoped, stays `copying`) rather than completing with
    a usable partial left behind.
  - A **user-chosen** keep (`kept`, from "copy the missing volumes") deliberately
    leaves the present volume in place; it is disclosed in the option label. Its
    contents are unverified, so the notice still warns about the legacy volume
    behind it.
  - **Start fresh / Dismiss** removes every present target not in `copied` and not
    in `kept` (i.e. the unclear partials) before recording `dismissed`; a removal
    failure aborts the dismissal.
  - A campaign reaches `completed` only when no such partial remains.
- Interruption handling: a volume-scoped copy failure removes that volume's
  partial destination and records the volume in `excluded`, so it is not retried
  this campaign while the others proceed. Previously completed volumes are
  recorded in `copied` and simply stop being necessary; user-kept volumes are
  recorded in `kept`.
- Cross-process safety: the campaign holds the shared host-only root-state lock
  (`state.WithRootState`, the same lock every launcher-global writer takes) for
  its duration and (re-)derives necessity under the
  lock, so a second session sees the in-flight status and never discards or
  re-copies a volume another session is copying. The root lock is deliberately
  held across the msb copy I/O, so a non-blocking acquirer (the upgrade check,
  the legacy updater fold) defers to a later run rather than racing a live copy.
- Crash safety: a copy stopped by a crash or kill runs no cleanup, but the
  persisted status is `copying`, so the next session treats every present
  private volume not in `copied`/`kept`/`excluded` as an unambiguous partial: it
  discards and re-copies exactly those, and leaves accounted-for volumes alone.
  Completion is a host-owned record, never a file inside the guest-writable
  volume.
- Symlink safety: the copy recreates symlinks without following them, and after
  the copy the host performs **no** further write into the copied tree (the
  completion record is host-side), so a symlink planted in a legacy volume
  cannot redirect a host write onto a host file outside the volume.
- Listing failure while a campaign is open: during a `copying` campaign a legacy
  `volumes/` directory that is *missing* counts as empty, so the campaign may
  finalize `completed`. A `volumes/` directory that exists but cannot be listed
  (permission denied, not-a-directory, or an I/O error) is a **campaign-scoped**
  failure: the campaign must not finalize, leaves `status: copying`, and retries
  next session. The offer explains the situation and tells the user to fix it
  manually and run the migration again (the same "quit and retry" semantics).
  This keeps a transient permission problem from permanently marking an
  under-migrated campaign complete. (Outside a campaign, in the `pending` state, a
  missing or unreadable legacy home still counts as "nothing usable to copy", and
  the offer warns and skips rather than blocking.)

## Persisted state

- **Necessity is derived, never stored.** Legacy necessity means a directory
  matching `agents-sandbox-home-*` under `~/.microsandbox/volumes/` whose name is
  not completed in the private home. The migration *status* only changes what
  "necessary" means (below); it is not itself a necessity record.
- The migration decision and any in-flight progress live in root
  `~/.local/state/agents-sandbox/state.yaml`, under a **`migrations` registry**
  keyed by migration name, so a future one-time migration adds a key without
  changing `RootState`'s shape:

  ```yaml
  migrations:
    runtime_home:
      status: copying        # copying | completed | dismissed
      copied:                # fully migrated; retained at a terminal word
        - agents-sandbox-home-1mjusbm3wikhb0
      kept:                  # present only while status: copying; user-dismissed, left in place
        - agents-sandbox-home-1mjusbm3wikhb1
      excluded:              # present only while status: copying; copy failed, destination removed
        - agents-sandbox-home-1mjusbm3wikhb2
  ```

- `status` is the only mandatory field; **absence of the `runtime_home` entry is
  the `pending` state** and is always derived, never written:
  - **pending** (absent) — offer if any legacy name is not present in the private
    home, or any present private volume is a legacy target (unclear status).
  - **copying** — a campaign is open. Necessary = legacy names minus the
    accounted-for names (`copied` ∪ `kept` ∪ `excluded`). A present private
    volume not accounted for is a partial: discard and re-copy. `copied` gives
    exact per-volume resume; `kept` records user-dismissed volumes; `excluded`
    stops a failed volume from being retried.
  - **completed** — campaign over, no offer, permanent.
  - **dismissed** — user chose start-fresh/dismiss, no offer, permanent.
- `kept` and `excluded` are transient: written only while `copying` and dropped
  when the campaign reaches a terminal word. `copied` is retained at the terminal
  word as the host-owned record of the volumes that were fully migrated, which
  the post-migration notice uses to tell which legacy volumes are safe to remove.
  Terminal words are permanent with no re-arm (unlike onboarding's source-hash
  re-arm); after `completed` or `dismissed`, agents-sandbox never re-offers and
  never re-probes.
- Concurrent sessions are serialized by the shared host-only root-state lock
  (`state.WithRootState`; the private `migration.lock` was retired in its favor).
  The flock auto-releases on
  process exit, so a crashed holder never pins the campaign. Necessity is
  (re-)derived under the lock; a second session therefore sees `copying` and
  never clobbers a live copy. The two terminal writes — the finalize to
  `completed` and the `dismissed` write — take the same lock and re-read the entry
  before writing, so a dismissal never overwrites a campaign that just finished
  (and vice versa).
- Completion is **host-owned**, never a file inside the guest-writable volume.
  The original design's in-volume `.agents-sandbox-copy-complete` sentinel is
  removed: it lived in a directory the guest can write, could be deleted to make
  a finished home look interrupted (a silent data-loss path), and its
  `os.WriteFile` followed a copied symlink to truncate a host file. The
  `migrations` entry replaces it as the sole completion record.
- Only the terminal words are long-lived (one line per migration the tool ships,
  not per run). There is no new state file: the registry lives in the already-
  existing root `state.yaml`, and the campaign reuses the shared root-state lock
  rather than adding a path. Because the PR had not shipped, the previous
  `runtime_home_migration.dismissed` key is replaced outright — no compat
  shim.

## Post-migration legacy-runtime notice

- Purpose: tell a ≤0.5.0 upgrader that agents-sandbox now runs its own isolated runtime
  and no longer uses or requires `~/.microsandbox`, so their system-wide microsandbox is
  now optional. This is the payoff of the whole decoupling and the only place a user
  learns it while it is true and they are present.
- **Audience: only upgraders with evidence agents-sandbox used the legacy home.** The
  notice never fires for a fresh install, nor for a user whose `~/.microsandbox` is their
  own unrelated microsandbox. Detection is **file-based** over the legacy home: it fires
  when `<legacyHome>/volumes` contains an `agents-sandbox-home-*` entry, or when
  `<legacyHome>/sandboxes` contains an `agents-sandbox-vm-*` / `agents-sandbox-task-*`
  entry (microsandbox's default per-sandbox state directory, `paths.sandboxes`). A missing
  or unreadable directory counts as absent; a bare `~/.microsandbox` with none of our
  artifacts is silent.
- **Instruct-only; never deletes.** agents-sandbox must not delete the legacy home: it is
  shared and may hold the user's own microsandbox data, and silent data loss is an
  anti-goal. The notice names both tiers and gives the exact commands, so the user acts
  deliberately: our own `~/.microsandbox/volumes/agents-sandbox-home-*` and
  `~/.microsandbox/sandboxes/agents-sandbox-{vm,task}-*` are safe to remove (selective
  `rm -rf`), whereas the whole `~/.microsandbox` is removable only if microsandbox was
  installed solely for agents-sandbox (full `rm -rf`). Only the tier(s) actually present
  are shown.
- **Explicit acknowledgment.** The notice requires the user to react (press a key) — it is
  a deliberate, once-ever moment, not scroll-past output. It needs a new "acknowledge"
  primitive on the `termio.UI` seam (real printer + `Mock`); `Confirm`/`Input` semantics
  do not fit. The primitive prints unconditionally: it is not gated by the level or
  `--quiet`, so a once-ever, interaction-required moment is never silently suppressed. It is
  the single presenter for both modes: interactive prints the full notice and waits,
  non-interactive prints the one-line form and returns immediately.
- **Trigger points** (interactive only):
  - immediately after a copy campaign finalizes `completed` (`finalizeMigration`);
  - immediately after the user chooses dismiss (`dismissMigration`);
  - on a later session when the migration is already terminal but our artifacts remain in
    the legacy home and the notice was never acknowledged;
  - in the `pending` state when there is nothing to copy but our artifacts are present.

  All four live in `runtimemigration.Offer`: it no longer returns early on a terminal
  migration, and runs the notice after the copy/dismiss decisions and on the terminal /
  nothing-to-copy fallthrough. The notice is best-effort — a state-read, detection, or
  acknowledgment failure warns and lets the session continue.
- **Uncopied volumes.** A legacy volume is *uncopied* unless the migration recorded it
  `copied` **and** its destination still exists in the private home. That covers a volume
  with no private counterpart (a failed copy, or one never attempted) and a volume whose
  private counterpart exists but was not recorded as `copied` — a user-chosen `kept`
  volume, whose contents are unverified. **Presence in the private home is not proof of a
  copy**: a `kept` volume shares its name with a present, unverified private volume, which
  is exactly the state the ambiguous-state copy path creates. Requiring both signals is
  what keeps the notice from advising the deletion of the only trustworthy copy. This is
  derived at render time from the two home listings and the retained `copied` record —
  never from the transient `kept`/`excluded` sets, which are dropped at the terminal write
  and are unavailable on a later session or on the dismiss path. The notice leads with a
  "do not remove" paragraph naming the uncopied volumes as not copied and still holding
  data, left in place, and then
  suppresses every command that would delete them: both the wholesale
  `rm -rf ~/.microsandbox` and the selective `~/.microsandbox/volumes/agents-sandbox-home-*`
  glob match an uncopied volume. The safe sandbox globs are still offered, and the volumes
  glob is replaced by a note to remove the remaining volumes individually. A failure to list
  the private home suppresses the destructive commands (treats every legacy volume as
  uncopied) rather than risk printing one that would delete data. An unreadable legacy
  `volumes` directory is handled conservatively for the same reason: it still counts as
  absent for *firing* detection, but while it cannot be listed the notice withholds the
  wholesale command too, because unlisted home volumes may still hold data. The notice
  reads the persisted registry itself at render time rather than a snapshot taken by
  `Offer`, so a campaign that finalized moments earlier in the same session is reflected
  (no over-warning) and the derivation still works on the dismiss path and on later
  sessions. Names printed by the notice are sanitized (control characters, including
  newlines and ESC, are stripped), so a hostile legacy-home directory name cannot forge
  notice lines or emit terminal escapes.
- **Persisted once-ever flag.** A second `migrations` registry entry,
  `legacy_runtime_notice`, records acknowledgment as a new terminal `acknowledged`
  status; absence is the pending state. This keeps the "absent = pending, terminal =
  permanent" semantics of the registry rather than adding a bool to `runtime_home`. The
  value's presence is the signal — `Offer` reads the entry only for its existence, never its
  status — so `acknowledged` documents intent; it is never written to the `runtime_home`
  entry. The acknowledgment is written in its own root-state transaction *after* the
  keypress (re-reading first, and a no-op when the entry already exists), so the root lock
  is never held across the user interaction.
- **Non-interactive sessions.** They cannot acknowledge, so they print a bounded one-line
  informational form (no removal commands) through the same ungated primitive and must not
  mark the notice acknowledged; an interactive session still surfaces the full notice. This
  applies under `--yes` too, which is non-interactive: it gets the line, never the prompt.
- Discoverable homes for the same fact (for users who never see the notice): a dedicated
  `docs/install/upgrading.md` page (the "Upgrading to 0.6" page, which owns the migration
  mechanics and the uninstall payoff — issue #208), README positioning ("no system-wide
  microsandbox required"), the CHANGELOG entry, and `doctor` reporting the private home.

## State-file placement

- Launcher-global state is the single scope-based root `state.yaml`
  (`specs/state/state-model.md`); this work adds only its `migrations.runtime_home` entry
  there and introduces no feature-named file of its own.

