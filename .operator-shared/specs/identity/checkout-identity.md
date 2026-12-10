---
description: Contract for splitting project identity in two (issue #144): a repo-scoped slug (origin-derived) driving the per-slug user config dir and the sandbox grouping label, and a checkout-scoped slug (resolved git common dir) driving state, VM name, home volume, locks/claims, and the runner image tag. Two clones of one remote get separate VMs/volumes; a checkout and the worktrees inside it share one. Includes the automatic, noticed migration that adopts the legacy origin-keyed identity (destroy the legacy VM, then move the state dir), the prune home-volume reference guard, the side-effect-free dry-run, and the rule that a worktree outside its checkout gets its own identity.
read_if: Two checkouts sharing one VM (issue #144), the repo-vs-checkout slug derivation, the runner-image tag identity, the `config paths` command, the checkout-identity migration and its notice, the retirement criterion for that migration, the prune reference guard, or the identity of a worktree outside its checkout.
---

# Per-checkout project identity (issue #144)

Status: implemented. The multi-agent/concurrency hardening, the lost-state recovery, the corrupt-state skip, and the shared-legacy volume claim are described below.
Date: 2026-10-19.

## Problem

`git.ProjectSlug()` hashes the **origin URL**, so every clone of one remote collapses to the same
`<repo>-<hash>` slug. That single slug keys the state dir, the VM name, the home volume, locks/claims,
the runner image tag, and the per-slug user config. Two separate checkouts therefore resolve to one
`state.Key{Slug, Agent}`: the second `agents-sandbox` finds the first checkout's VM, attaches to it,
and inherits its `/workspace` bind (the mount is fixed at VM creation). Files written in the second
checkout land in the first.

The origin-derived slug is also the *only* slug, so the config namespace, which should be shared by
all clones of a remote, is inseparable from the stateful artifacts, which should not be.

`../worktrees/worktree-layout.md` (#145) deliberately kept "one origin, one VM" for worktrees. That premise
is wrong for independent clones and is corrected here; the worktree behavior it introduced (bind the
smallest enclosing checkout, guest CWD derivation) is preserved.

## Decision: two slugs, one derivation each

Project identity splits into two `<folder>-<14-char base36 hash>` slugs, each governing the artifacts
whose correct unit it matches.

- **repo slug** — derived from the origin remote URL. Exactly today's `ProjectSlug()` value.
- **checkout slug** — derived from the resolved git **common dir** (the shared `.git` of a checkout and
  all its worktrees). New value.

The name parsers (`naming.ParseVMName`, `ParseHomeVolumeName`, `ParseImageTag`) are untouched: both
slugs keep the `<folder>-<hash>` shape they already parse.

## Derivation

- **repo slug** = `sanitize(origin repo last path segment) + "-" + HashID(origin URL)`; falls back to
  the checkout folder/basename when there is no origin, and to the CWD path when not in a repo. This is
  the current `projectSlug`/`identitySlugs` behavior, unchanged. **Exception:** a bare root (a bare repository, which
  has no worktree) records the old path-derived slug as an additional legacy identity
  (`Identity.LegacyRepoSlugs`) instead of dropping it, because that is where its pre-split state and
  per-slug config live; see Migration.
- **checkout slug** = `sanitize(origin repo last path segment, or checkout basename when no origin) +
  "-" + HashID(resolved git common dir path)`. The folder name still comes from the origin so two
  clones read `foo-<hashA>`, `foo-<hashB>`. The hash input is the symlink-resolved common dir, so all
  worktrees of one checkout (nested, or the bare `<root>/.git` layout) share a checkout slug, and two
  clones differ. The derivation resolves symlinks **internally**, so every entry point (run, stop, kill,
  volume ops, build) hashes the same path — otherwise `/tmp` vs `/private/tmp` on macOS would make `run`
  and `stop` compute different checkout slugs.
- **non-repo folder**: both slugs are `<folder>-<hash(cwd)>` (today's fallback); behavior unchanged.
- **subdirectory of a checkout**: the checkout slug is the checkout root's, matching the `/workspace`
  bind root from #145.
- **outside worktree**: its own identity (below) — it cannot share its checkout's VM, so it gets one of its own.
- **linked worktree vs plain `.git` file**: a linked worktree is recognized only by a `.git` file whose
  recorded gitdir names a registration directory `<shared>/worktrees/<name>` (one final path segment,
  validated on the raw text before it is made absolute) that carries a `commondir` marker. A
  `--separate-git-dir` checkout and a submodule are `.git` files too — and `<ancestor>/worktrees/<name>.git`
  even matches a registration's shape — but lack the marker, so they are ordinary checkouts that bind their
  own worktree, never outside worktrees.

`ResolveIdentity` folds the former `ResolveWorkspaceLayout` and `projectSlugAt` into one pass and exposes
`WorktreeRoot` and `Bare` (read from the common git dir's `core.bare`) so the bare project-config resolver
(`configpaths.resolveProjectConfig`, #247) can consume it. It returns `(Identity, error)` and refuses an
unresolvable cwd or git dir instead of hashing a fallback path — the raw input or the unresolved absolute
path — which would silently mint a new checkout identity (state, VM, home volume) for the same physical
project (#354). The cwd-derived test accessors `MustRepoSlug`/`MustCheckoutSlug` panic rather than return
such a slug; production reads the `Identity` fields. `git.BareCheckoutRoots` is the one other
`ResolveIdentity` consumer and stays tolerant: it reports "not in a bare checkout" on that error (installed
into `configpaths` through `UseBareCheckoutLocator`), so an unresolvable cwd degrades the project-config base
to the relative constant instead of failing the read, because the project config directory is not
identity-keyed. `git.ProjectSlug()` retires in favor of `ResolveIdentity`; `internal/git` stays a leaf
— hashing and layout inspection only, no knowledge of state paths or config dirs — which keeps
`cmd`/`session`/`vm` cycle-free.

## Which artifact uses which slug

| Artifact | Identity |
|---|---|
| Per-slug user config dir `$XDG_CONFIG_HOME/agents-sandbox/<slug>/` | **repo** |
| Sandbox grouping label `org.agents-sandbox.project` | **repo** |
| State dir `$XDG_STATE_HOME/agents-sandbox/<slug>/…` (state, `claims/`, `<agent>/clients/`) | **checkout** |
| VM name `agents-sandbox-vm-<slug>-<agent>` | **checkout** |
| Home volume `agents-sandbox-home-<slug>-<agent>-<ts>` | **checkout** |
| Locks under `<state>/locks/` keyed by project | **checkout** |
| Runner image `agents-sandbox/runner-<slug>:<agent>-latest` | **checkout** |
| Notify dedup claims (via `state.AcquireClaim`) | **checkout** |

The `org.agents-sandbox.project` label keeps the **repo** slug so `list --label project=<repo>` groups
every clone's sandbox; the sandbox **name** carries the checkout slug and is the exact identifier.
Nothing keys ownership off this label (prune parses names), so the change is safe. `createProjectVM` threads
the repo slug in from the identity, never from `state.Key`; `state.Key` keeps a single slug — the checkout
slug, which names the VM.

## Runner image

The runner image is built from checkout-local inputs (the project Dockerfile and project config in
that checkout), so a checkout-scoped tag is the correct identity: two clones on different commits can
hold different images without fighting over one tag.

"Reuse across clones" becomes best-effort, not a shared tag: two clones with identical inputs each
compute the same content identity, so the second build is a **cache hit** against the shared BuildKit
cache, and the microsandbox content store should hold one blob behind two tags (containerd's store is
content-addressed; verify msb keys by digest). This trades the guaranteed single build of a shared tag
for correctness, and it means an identical pair costs one extra cached build rather than zero.

Consequence for upgrades: the msb seam exposes no image tag/retag operation (`ImageLoad`,
`ImageRemove`, `ImageInspect`, `ImageInspectDetail`, `ImageList`, `ImagePrune`, `ImageGet` only), so a migrated project
cannot re-point its existing image at the new tag — it rebuilds. Cache-assisted, but it needs the
builder working and, on a cold cache or offline, network for the base/agent layers.

## Config

Config stays on the **repo slug**, so its path is byte-identical to today and is shared by every clone
of a remote. No config migration — except for a bare root, whose pre-split per-slug config directory
(the path-derived slug) is renamed onto the repo slug during adoption, and only when the target does not
already exist (see Migration). Because the launcher-config resolver is built *before* adoption runs, the
resolver reads the **legacy** per-slug dir when it holds a config file and the repo-slug dir does not
(`effectiveConfigSlug` in `cmd/agents-sandbox`); otherwise the triggering run would load defaults instead
of the user's saved settings. That fallback is read-only, so `--dry-run` stays side-effect-free.

The only real gap is discoverability: nothing today prints the slug or the per-slug dir. Add
`agents-sandbox config paths` (plural) printing every config layer in precedence order, including the
concrete per-slug user dir (the effective layer, i.e. a bare root's legacy dir while it is still pending)
and the resolved repo slug, and stating that repo-wide knobs belong in the committed project config
(`.agents-sandbox/config.yaml`) or the generic user config. A `config edit` helper to create/open the
per-slug `config.yaml` is optional. The ordered-multi-dir resolver machinery from
`../agents/opencode2.md` is available but not required, since nothing renames.

`config paths` prints the layer block to stdout through `Outf` and the "where to put what" hint to stderr
through `Infof`; one `viperconfig.ConfigLayers(slug)` list drives both the display and `NewResolver`'s
file-layer merge, so the reported order and the merged order cannot drift. A file layer shows its dir with a
`(missing)` marker when no config file is there, the block ends with a `repo slug:` line, the per-slug layer
reads the *effective* config slug (`configpaths.UserSlugConfigDir`) while the label stays the repo slug, and
`--quiet` suppresses the `Outf` layer block but not the `Infof` hint. `--format json` is deferred until asked
for.

## Outside worktrees: their own identity

#145 warned and bound CWD for a worktree outside its checkout. Under checkout identity that is not enough:
an outside worktree and its main clone share the same git common dir, so hashing the common dir would give
them **one** checkout slug and therefore one VM whose `/workspace` bind can only be one of the two — the
#144 collision. Refusing would be deterministic, but it would take the tool away from every worktree that
lives outside its checkout, which includes the ones opencode creates under
`~/.local/share/opencode/worktree/` and the sibling worktrees of a bare clone.

So an outside worktree becomes its own checkout: `ResolveIdentity` hashes the **worktree root** instead of
the git common dir, binding that worktree root at `/workspace` with its own state, VM, home volume and image
tag. The bind root does not follow the cwd: a run from a subdirectory of the worktree binds the worktree
root and starts the agent in the subdirectory, exactly as an inside-worktree does. #145's rule is "bind the
smallest enclosing checkout that contains the CWD", and under this change the outside worktree is that
checkout — binding the cwd instead would hand the agent a workspace with no repository above it, and would
make the mount source (and so the reconfig fingerprint) depend on which directory the run started in.
`OutsideWorktree` stays a reported fact on the identity, naming the distinction, but nothing refuses on it
and no caller has to special-case it.

Because only the worktree is bound at `/workspace`, its `.git` file points at a git dir outside the bind, so
`git.Identity` also carries `SharedGitDir` (the resolved path) and `RecordedSharedGitDir` (that path as the
`.git` file records it). `prepare.withSharedGitDirMount`, wired in `PrepareSandbox`'s resolve-identity stage,
adds a read-write bind of `SharedGitDir` at `RecordedSharedGitDir` so git resolves inside the VM (#426). It
warns and leaves the mounts unchanged when the recorded path is relative (it cannot resolve in the guest) or
cannot be resolved to a mount target, and a configured mount at the same target wins.

What this costs: an outside worktree no longer shares state or a home volume with its checkout or with its
sibling worktrees, so it onboards and authenticates on its own. "One VM per checkout" therefore means "one
per enclosing checkout root, or one per detached worktree". The #145 layout is still the cheaper one:
worktrees kept *inside* the checkout share its VM, state, volume and image.

An outside worktree's *legacy* identity was the origin-derived repo slug, so adoption applies to it like any
other checkout — and it therefore suffers the same asymmetry as a second clone: whichever cwd adopts first
takes the legacy state, and the others start fresh.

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
   entry (see Prune safety).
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

## Prune safety

A migrated project keeps a home volume whose name embeds the **legacy** repo slug (`home_volume` rides
along), while the legacy slug is now stale. Because `pruneHomeVolumes` removes any volume whose
name-parsed key is in `ToPrune`, and the just-upgraded legacy VM can land in `ToPrune[<repoSlug>]`, a
`prune` run *before* the first post-upgrade `run` would otherwise delete the preserved volume and then
`state.RemoveHomeStateIf(<repoSlug>)` the very state adoption needs — losing auth and state.

Fix: `pruneHomeVolumes` must **fail closed on any volume name referenced by an existing state file**
(via `state.HomeVolumeReferences()`, as `volume remove` already does), so prune never deletes a volume a
state file points at. Failing closed means **skip that volume and report it**, not abort the prune — the
treatment `pruneSandboxes` already gives a replaced sandbox; the
skip happens before the dry-run branch, so a dry run reports the same kept set — and a
skipped volume's key must not reach `removeStateForGoneKeys`
(`internal/sandbox/pruning/volumes.go`), which would otherwise delete the very state adoption needs.
An unreadable state file surfaces as a `HomeVolumeReferences()` error, which aborts the volume pass as it
does in `volume remove`. `HomeVolumeReferences()` also reports a pending `recovered_home_volume` (the
VM-only adoption arm), so prune protects the volume during the window between adoption and the first
recovery. Images already have their own removal guard. Prune cannot trigger adoption
(recovery needs the checkout context, which prune is cwd-agnostic about and which state files do not
record), so the reference guard is the whole fix. Reclaiming the legacy **VM** by prune is accepted:
its absence does not block adoption, which recreates it over the preserved volume.

## Backwards compatibility

- Per-slug user config: unchanged path, shared across clones, no migration.
- Home volume and its auth/data: preserved; only the VM is recreated.
- State: preserved by the directory move (including fingerprints and upgrade/provenance fields).
- Image: rebuilt once under the new tag (cache-assisted); cannot be re-tagged.
- Non-repo folders: unchanged.
- Nested/bare worktrees: unchanged sharing (one VM per checkout).
- Outside worktrees: own identity (was: warned and bound CWD — a worktree of a checkout no longer shares that checkout's VM, state or volume).

## Non-goals

- Changing the #145 mount rule or guest-CWD derivation beyond giving an outside worktree its own identity.
- An `asb worktree` command or any change to `--worktree` / daemon worktrees.
- A git-dir identity marker: identity is path-derived (see limitations).

## Known limitations

- **Moving a checkout changes checkout identity.** The common dir path is the hash input, so a moved
  or renamed checkout gets a new checkout slug, a fresh VM/volume/image, and does not find the state it
  adopted under the old path. (Today a move keeps the origin slug.) A git-dir identity marker would fix
  this and was deliberately deferred.
- **A symlinked path resolves once, for good.** Identity derivation resolves symlinks internally, so a
  project **without an origin** that is reached through a symlink hashes the physical path from now on and
  gets a new repo slug — hence a new per-slug user config dir and a new state directory — the first time it
  runs after this change. Projects with an origin are unaffected: their slug hashes the origin URL.
- **A first-post-upgrade run needs the builder.** The image tag changes, so a cold-cache or offline
  first run rebuilds.
- Two clones with divergent Dockerfiles each build their own image (by design).
