---
description: 'Contract for splitting project identity in two (issue #144): a repo-scoped slug (origin-derived) driving the per-slug user config dir and the sandbox grouping label, and a checkout-scoped slug (resolved git common dir) driving state, VM name, home volume, locks/claims, and the runner image tag. Two clones of one remote get separate VMs/volumes; a checkout and the worktrees inside it share one. Covers the derivation, the artifact-to-slug table, the prune home-volume reference guard, the side-effect-free dry-run, and the rule that a worktree outside its checkout gets its own identity.'
read_if: 'Two checkouts sharing one VM (issue #144), the repo-vs-checkout slug derivation, the runner-image tag identity, the `config paths` command, the prune reference guard, or the identity of a worktree outside its checkout; for the automatic legacy-identity adoption and its retirement, see checkout-identity-migration.md.'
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
  per-slug config live; see [Migration](checkout-identity-migration.md).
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
already exist (see [Migration](checkout-identity-migration.md)). Because the launcher-config resolver is built *before* adoption runs, the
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
lives outside its checkout, which includes the ones opencode2 creates under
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

## Migration

Adoption of a legacy origin-keyed identity — its trigger, destroy-before-move actions, notice, retirement
criterion, and the compatibility guarantee — has its own contract: [checkout-identity-migration.md](checkout-identity-migration.md).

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
