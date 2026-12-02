---
description: Design for making the microsandbox image cache usable after an SDK/runtime line crossing — the v0.7→v0.8 manifests lack `pull_auth: local_archive`, so v0.8 sandbox-create falls back to a Docker Hub pull and fails with `Not authorized`; the fix is a one-time, per-runtime-line forced re-load of the launcher's runner images, gated by a version marker in the private runtime home.
read_if: Working on the post-SDK-upgrade image-cache refresh, the `image-cache.version` marker, the CLI-preflight hook, the `image-cache.lock`, or diagnosing a `registry error: Not authorized` on a locally built runner image after an msb update.
---

# Refresh the microsandbox image cache after an SDK/runtime line crossing

Date: 2026-11-29

## Intent

After the microsandbox SDK crossed v0.7 → v0.8, users upgrading from a 0.7-line
launcher hit a hard failure the first time a runner image is used:

```
Starting project VM failed (0.8s): image error: registry error: Not authorized:
url https://index.docker.io/v2/library/<slug>/manifests/<agent>.<contentid>
```

The image is locally built; there is no such image on Docker Hub, so the pull can
only fail. `EnsureLoaded` reports the cache current and skips the load, yet the
sandbox-create path pulls anyway.

Root cause (reproduced on the dev VM with the SDK directly, no KVM needed):

- A runner image loaded by the v0.7.16 runtime is stored in the private home's
  cache with a manifest JSON (`$MSB_HOME/cache/manifests/<hash>.json`) that lacks
  the `pull_auth` field.
- The v0.8.3 runtime writes `"pull_auth": "local_archive"` into that manifest.
  With the field absent, v0.8 treats the local reference as a remote image and
  pulls it, normalizing to `docker.io/library/<slug>` — the 401.
- Every read API still succeeds on the stale entry: `Image.List`, `Image.Get`,
  and `Image.Inspect`. So nothing the launcher currently checks notices.
- Re-`Image.Load`ing the reference with v0.8 rewrites the manifest (adds only
  that field; no duplicate `image_ref` rows) and create then resolves locally.

The launcher already force-reinstalls the runtime on the crossing
(`internal/sandbox/runtime/runtime.go` `repairRuntime`), but that replaces the
msb binary and libkrunfw only; it never revisits cached image manifests. So the
crossing leaves a cache that lists images it cannot resolve.

**When it bites.** The 401 is raised only on a path that resolves the image: the
project-VM create/recreate and the home prefill. Attaching to an existing VM
takes `EnsureProjectVM`'s lock-free fast path (`resolveExistingVM`) and never
calls `EnsureLoaded`; a runner-image content change yields a fresh
content-addressed ref that misses the stale cache. So alternating binaries that
only reattach, or that rebuild the image, show no failure even though the cache
is still stale — which is why switching between a 0.8 build and a 0.7 build can
appear issue-free.

This design adds a one-time forced re-load of the launcher's runner images,
keyed on the runtime line, so the cache is usable again after the upgrade.

## Goals

- After the launcher upgrades across an msb line, the runner images the launcher
  uses resolve locally again — no Docker Hub pull, no registry auth error.
- Repair installs that **already crossed** (the reporter's state), where no
  marker exists on disk.
- One-time per crossing: after the cache is refreshed, later runs pay only a
  cheap check.
- Keep the launcher's `RootState` schema at 4 (do not forfeit the same-line
  0.8.1 → 0.8.0 launcher downgrade).
- Cover every path that later uses a runner image, not only the project-VM
  create: the home-volume prefill and the volume operations use the same cache.

## Non-goals

- Making a cross-msb-line downgrade work (0.8 → 0.7). Out of scope; the refresh
  only repairs a cache a v0.8 process is about to use. Note the runtime database
  is forward-only only in the sense that a runtime refuses a home carrying
  *newer migrations*: v0.7.16 and v0.8.3 ship an identical `seaql_migrations`
  set, and a v0.7.16 SDK opens and reads a v0.8.3-created home cleanly (checked
  on the dev VM). So an alternating-binary switch is interoperable — the failure
  here is a cache manifest-format difference, not a database one.
- Teaching the launcher to read or edit the runtime's cache/manifest format.
  That is an SDK internal that already changed once.
- Changing `EnsureLoaded`'s candidate rule (content → name → legacy refs) or its
  digest comparison.
- Refreshing images that were loaded by v0.8 — there is nothing to fix.

## Anti-goals

- A fix that only protects installs that cross after this ships, leaving the
  installs already broken broken.
- A failed refresh that silently proceeds so the user still meets the 401 at
  create.
- Deleting a valid cached entry on a transient Docker error.
- Bumping `RootStateSchema` (which would make 0.8.0 refuse a 0.8.1 document).
- Writing into the runtime's cache files directly.

## Constraints

- The private runtime home is fixed and unconditional
  (`specs/volumes/runtime-home-decoupling.md`): `configpaths.MSBHome()`,
  `$MSB_HOME` set to it at startup.
- `PinnedRuntimeVersion()` is `msbSdk.SDKVersion()` — the exact version whose FFI
  writes the manifest format, so it is the precise key for "which runtime wrote
  this cache".
- `RootStateSchema` bumps on any persisted-field change (enforced by
  `TestRootStateSchemaFieldsArePinned`); adding a `RootState` field is a schema
  bump.
- The home lock is never held across external msb I/O; a multi-GB load is exactly
  the I/O the state-model warns about. The refresh must not hold the root lock,
  a `HomeState` lock, or the project-VM `ensure-vm.lock` across its work.
- `--dry-run`/preview makes no runtime download/install and writes nothing; it
  returns before `PrepareSandbox`, so it never reaches image loading.
- Do not depend on the v0.7.x SDK in the module (version collision and an extra
  module); the old-runtime repro lives in a throwaway module or a documented
  host check, not in the shipped graph.

## Approaches considered

- **A — machine-wide one-time forced re-load, keyed on the SDK version.**
  Chosen. Record the SDK version that last refreshed the cache; when it differs
  from the pinned version (or is absent), walk the launcher-owned runner images
  and re-load each from its Docker tag with the current runtime. Fixes
  already-crossed installs (absent marker = stale), keeps SDK-format knowledge
  out of the launcher, and covers every image-user because the re-load rewrites
  the manifest.
- **B — lazy per-image re-load, keyed on a per-project record.** Add an
  `image_cache_version` to `HomeState` and force-load in `EnsureLoaded` when it
  differs. More surgical, less first-run cost; rejected because it needs a
  `HomeStateSchema` bump (5 → 6), only fixes projects the user actually runs, and
  spreads the version check across `EnsureLoaded`'s call sites.
- **C — validate the cache entry at the seam.** Have the msb adapter report
  whether a cached ref is create-resolvable (read the manifest's `pull_auth`, or
  a future SDK query) and treat an unresolvable entry as a miss. Cleanest
  semantics and no bookkeeping; rejected because it couples the launcher to the
  runtime's on-disk manifest format, which is an SDK internal and silently
  re-breakable.

## Decisions

- **Approach A.**
- **Marker location: a file in the private runtime home**, not launcher state.
  `$MSB_HOME/.agents-sandbox/image-cache.version`, one line, the SDK version whose
  runtime last refreshed the cache. This is launcher bookkeeping *about the
  runtime home*, alongside `runtime.lock` (already in
  `$MSB_HOME/.agents-sandbox`), so it needs no `RootState` field and no schema
  bump. The alternative (a `RootState.image_cache` field) is rejected on the
  schema-bump constraint.
- **Stamp granularity: the exact `PinnedRuntimeVersion()`.** A patch bump costs
  one extra reload; that is safe and infrequent. Stamping only major.minor would
  miss a within-line manifest change.
- **Hook: the CLI preflight, for commands that can create a sandbox.** The
  refresh runs once per process after `prepareMSBRuntime`, before any project
  lock is taken, gated by a `commandRefreshesImageCache` predicate over `run`,
  `shell`, the `sandbox` run/shell subcommands, and the `volume`
  migrate/reset/edit operations. Hooking it inside `EnsureLoaded` (the first
  image use) was rejected: `EnsureLoaded` runs under the per-project
  `ensure-vm.lock` (`vm_lifecycle.go` `EnsureProjectVM`) and the volume/prefill
  flows, so a machine-wide multi-GB reload there would hold that lock while other
  sessions wait on `image-cache.lock` — and it would run a reload on the first
  `asb image list` after a crossing.
- **Iterate cached references, not Docker tags.** Each cached runner ref is
  re-loaded under its own spelling (content ref, name ref), so every entry
  `EnsureLoaded` might return is rewritten. Deduping to one load per Docker tag
  assumes the manifest is shared across ref spellings; the pass must not depend
  on that. Redundant loads for a multi-ref image are accepted.
- **A Docker not-found is the only reason to remove an entry.** The refresh is
  destructive only when the source image is confirmed gone. The Docker adapter
  gains a not-found classifier (moby `errdefs.IsNotFound`), and any other
  `ImageInspect` error (daemon restarting, permission, cancellation) is a
  per-image failure that keeps the entry and leaves the marker stale — never a
  removal.
- **Blocking lock, marker re-checked under it.** A concurrent session must not
  create a sandbox from an unrefreshed cache, so a second session waits on
  `image-cache.lock` and then finds the marker current.
- **Marker written only on full success.** Per-image failures warn, the marker is
  left stale, and the next run retries. The pass is idempotent, so a retry
  re-loads already-fixed images too — accepted, because failures are rare and the
  alternative is per-image success state.
- **Inform, do not prompt.** There is no valid decline: the crossing already
  happened before the refresh could ask, and declining only leaves the cache that
  produces the 401 at create. The refresh is launcher-owned, local, and touches
  no user data, matching the silent `repairRuntime` precedent rather than the
  prompting runtime-home copy (which can be declined because it moves the user's
  data). A prompt would also have to be skippable for non-interactive runs, which
  defeats it.
- **File the missing-`pull_auth` tolerance upstream** as an SDK defect: v0.8
  should treat a local manifest without the field as local rather than pulling.

## The design

### Marker and lock

- `$MSB_HOME/.agents-sandbox/image-cache.version` — text, the SDK version.
- `$MSB_HOME/.agents-sandbox/image-cache.lock` — `hostlock.AcquireExclusive`.

`configpaths.MSBHome()` resolves the home; it exists by the time the preflight's
runtime step has run.

### The refresh step

A function in `internal/sandbox/image`, e.g. `RefreshRunnerImages(ctx, dclient,
mclient, ui)`, invoked from the preflight:

1. Read the marker. If it equals `PinnedRuntimeVersion()`, return (the cheap
   path).
2. Acquire `image-cache.lock` (blocking). Re-read the marker under the lock; if
   it is now current, release and return.
3. `mclient.ImageList(ctx)`; keep refs where `naming.IsRunnerImageRef(ref)`.
4. For each ref, `naming.ParseImageTag(ref)` → `(Slug, Agent)`. A ref that yields
   no pair (a legacy prefixed digest ref) is left to `prune`.
5. Per ref, with `tag := naming.DockerImageRef(slug, agent)`:
   - `dclient.ImageInspect(ctx, tag)` succeeds → `dclient.ImageSave(ctx,
     []string{tag})` then `mclient.ImageLoad(ctx, ref, reader)` (the
     `EnsureLoaded` load sequence), rewriting the manifest for this ref under the
     current runtime.
   - Inspect returns **not found** → `mclient.ImageRemove(ctx, ref, …)` to drop
     the entry `EnsureLoaded` would otherwise trust; the normal
     `ensure-image`/`EnsureLoaded` path re-loads or rebuilds it later.
   - Inspect returns any **other** error, or the load fails → record a per-image
     failure, warn with the ref, keep the entry, continue.
6. If no image failed, write the marker = `PinnedRuntimeVersion()`. Otherwise
   leave it stale so the next run retries.

### Hook and wiring

In `cmd/agents-sandbox/commands.go`'s `PersistentPreRunE`, after
`prepareMSBRuntime` returns and only when `commandRefreshesImageCache(cmd)`, call
the refresh. A refresh failure warns and does not abort the command (the image
layer is not the session's job), but it must be visible so a later `Not
authorized` is understood. The refresh is invoked at most once per process
(idempotent and marker-gated, so a repeated call is a file read).

### Informing the user

- Before the work: a one-line notice naming the cause and that it is one-time,
  e.g. "refreshing the runner image cache for the microsandbox update (N
  image(s))".
- Over the loads: a `UI.Spinner` (the prefill and project-VM creates already use
  one).
- On completion: a line with the count; nothing when the marker was current.
- On failure: a warning that the cache could not be refreshed for the
  microsandbox update, naming the refs; the session still starts.
- When a cached entry is removed because its Docker image is gone: say so, since
  the consequence is that the next run rebuilds that runner image.
- Interruptible: Ctrl-C mid-refresh leaves the marker stale, so the next run
  retries.
- `doctor` gains a line for the marker state.

### Test gating

The refresh runs only against real clients: gate it on the existing
`msbsandbox.IsRealClient()` (the `runtime.go` `runtimeClientIsReal` precedent), so
cmd/vm/volume tests that drive mock docker/msb clients do not execute the real
marker/`hostlock`/`ImageList` path. The `image` package unit tests drive the
refresh function directly with the msb/docker doubles, and the preflight seam is
settable so a `cmd` test asserts the predicate and the call.

## What is left to the builder

- The exact name/shape of the refresh call and the `commandRefreshesImageCache`
  predicate, kept consistent with the existing `commandNeedsMSBRuntime` shape.
- Whether an in-use stale entry (a live VM still referencing it) whose Docker tag
  is absent is removed or skipped; the safe default is to remove without force
  and warn on the in-use refusal, relying on the content-ref change after a
  rebuild to stop `EnsureLoaded` trusting the old ref.
- The precise UI wording and level (`Verbosef` vs a spinner line vs a one-time
  notice).
- The test split beyond the real-client gate above: which behaviour is an `image`
  unit test, which a `cmd` test, and the host-only old-runtime repro placement.
- Whether the pass also prunes stale legacy-prefixed refs it cannot map, or
  leaves them to `prune`.

## Verification

- **Unit (`internal/sandbox/image`)**: marker current → no walk; marker absent or
  stale → walk; ref → Docker-tag mapping incl. a legacy ref left alone; iterate
  refs (two refs for one tag both reloaded); Docker present → `ImageSave` +
  `ImageLoad`; Docker not-found → `ImageRemove`; a **transient** `ImageInspect`
  error keeps the entry and does not stamp; a load failure does not stamp; a
  second call is marker-gated.
- **Locking**: a second caller waits and then finds the marker current (hostlock
  double or a `-count`-safe test).
- **`cmd`**: the refresh is reached on `run`/`shell`/`sandbox run`/`sandbox
  shell`/`volume migrate|reset|edit` and not on inspection-only commands; the
  real-client gate keeps mock-driven tests off the real path.
- **Host-only repro (`msb`-tagged, or the throwaway module)**: load a small image
  with the v0.7.16 SDK into a home, open it with the pinned SDK, assert the
  pre-refresh create fails with `registry error: Not authorized` and the
  post-refresh create no longer does. The dev VM can run this (no KVM needed for
  the resolution failure); it is the regression proof.
- **Docs**: `docs/troubleshooting.md` gains the symptom and the automatic
  refresh; `.operator-shared/guides/dev-environment.md`'s trap section is
  updated to say it is now auto-repaired (the fresh-`MSB_REUSE_ROOT` workaround
  stays for a pre-fix binary or a manually seeded root); a new
  `specs/runner-image/image-cache-refresh.md` owns the contract; a
  `changelog.d/<PR>.fixed.md` fragment.

## Sequencing

1. The Docker not-found classifier and the refresh function + marker/lock in
   `internal/sandbox/image`, with unit tests.
2. The CLI-preflight predicate and wiring, with the real-client gate and cmd
   tests.
3. The host repro harness and the manual pass on a KVM host.
4. Docs, spec, guide, changelog.
5. Upstream issue for the missing-`pull_auth` tolerance.
