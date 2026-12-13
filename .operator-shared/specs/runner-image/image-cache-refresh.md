---
description: 'Contract for refreshing the launcher-owned runner images in the microsandbox image cache after an msb line crossing - a v0.7-written cached manifest has no `pull_auth`, so the v0.8 create path pulls the local reference from Docker Hub and fails `registry error: Not authorized`; the launcher re-loads each runner ref once per pinned runtime version, gated by a marker and lock in the private runtime home.'
read_if: 'Changing the post-crossing image-cache refresh, the `image-cache.version` marker or `image-cache.lock` (`runtime.ImageCacheStateDir`/`ImageCacheMarkerPath`/`ImageCacheVersion`), `image.RefreshRunnerImages`/`EnsureCacheFresh`/`refreshRunnerImages`, the `commandRefreshesImageCache` preflight predicate, the doctor''s image-cache line, or `docker.IsNotFound`; or diagnosing a `registry error: Not authorized` on a locally built runner image after an msb update.'
---

# Runner image cache refresh after an msb line crossing

## The crossing

Microsandbox stores each loaded image under its reference in the private runtime
home's cache. A runner image loaded by the v0.7 runtime is written with a
manifest (`$MSB_HOME/cache/manifests/<hash>.json`) that lacks the `pull_auth`
field; the v0.8 runtime writes `"pull_auth": "local_archive"` there. With the
field absent, the v0.8 sandbox-create path treats the local reference as a
remote image and pulls it, normalizing the reference to
`docker.io/library/<slug>`, which fails because no such image exists on Docker
Hub:

```
Starting project VM failed (0.8s): image error: registry error: Not authorized:
url https://index.docker.io/v2/library/<slug>/manifests/<agent>.<contentid>
```

Every read API still succeeds on the stale entry (`Image.List`, `Image.Get`,
`Image.Inspect`), so `EnsureLoaded` reports the cache current and no existing
check notices. The failure is raised only on a path that resolves the image — the
project-VM create/recreate and the home prefill; a run that only reattaches to a
running VM, or that rebuilds the image (a fresh content-addressed ref), shows no
failure. The launcher's runtime repair (`repairRuntime`, `specs/volumes/runtime-home-decoupling.md`)
replaces the msb binary and libkrunfw on the crossing but never revisits cached
image manifests, so an install that already crossed stays broken until the cache
is refreshed. `image-build.md` owns what is loaded and why; this spec owns the
refresh.

The refresh re-`Image.Load`s each launcher-owned runner reference from its Docker
tag, which rewrites the manifest under the current runtime and makes create
resolve locally. It is **one-time per crossing**: `PinnedRuntimeVersion()`
(`msbSdk.SDKVersion()`, the exact runtime whose FFI writes the manifest format)
is the key, so a patch bump costs one extra reload.

## Marker and lock

The marker and lock live in the launcher's private runtime home, alongside
`runtime.lock`, in `<MSBHome>/.agents-sandbox/`. `internal/sandbox/runtime` owns
that path so the lock and marker cannot drift apart:

- `runtime.ImageCacheStateDir()` — `runtimeLockDir()`, `<MSBHome>/.agents-sandbox`.
- `runtime.ImageCacheMarkerPath()` — `<MSBHome>/.agents-sandbox/image-cache.version`. Text: the runtime version that last refreshed the cache.
- `runtime.ImageCacheVersion() (string, bool)` — the trimmed marker content and whether the marker is present; a missing or unreadable marker is `("", false)`, never an error.
- `runtime.ImageCacheStateDir()` + `image-cache.lock` — `hostlock.AcquireExclusive`.

The marker is launcher bookkeeping **about the runtime home**, not launcher
state: it needs no `RootState` field and no schema bump, which preserves the
same-line launcher downgrade. `configpaths.MSBHome()` resolves the home; it
exists by the time the preflight's runtime step has run.

## Preflight hook and predicate

`cmd/agents-sandbox/commands.go`'s `rootCmd.PersistentPreRunE` calls the refresh
once per process, after a successful `prepareMSBRuntime` and before any project
lock is taken, and only when `commandRefreshesImageCache(cmd)` is true. The
refresh seam is `refreshImageCache` (production `image.EnsureCacheFresh`) wrapped
by `runImageCacheRefresh`, which **warns and never aborts**: the command's own
work can proceed against the existing cache, and `not authorized` at create is
what names the unrefreshed state.

`commandRefreshesImageCache` is true exactly for commands that can create a
sandbox, keyed on `cmd.Name()`:

- The bare root command (`naming.Prefix`), which carries the implied `run` — a bare `agents-sandbox`.
- `cmdRun`, `cmdShell`, `cmdMigrate`, `cmdReset`, `cmdEdit`. These names also cover `sandbox run`/`sandbox shell` and `volume migrate`/`reset`/`edit`.
- False for everything else, including `build`, `list`, `image`, `prune`, and `doctor`.

Two guards keep the refresh off paths that must not pay for it or cannot use it:

- A preview (`--dry-run`) returns before `prepareMSBRuntime` and never refreshes.
- `image.EnsureCacheFresh` is inert unless `msb.IsRealClient()`, so mock-driven `cmd`/`vm`/`volume` tests never reach the real marker, lock, or cache walk.

Hooking inside `EnsureLoaded` was rejected: it runs under the per-project
`ensure-vm.lock`, so a machine-wide multi-GB reload there would hold that lock
while other sessions wait, and it would fire on the first `asb image list` after
a crossing.

## The refresh walk

`RefreshRunnerImages(ctx, dclient, mclient, ui, runtimeVersion)`:

1. If `cacheFresh(runtimeVersion)` (`runtime.ImageCacheVersion()` equals the pinned
   version), return — the cheap no-op path.
2. Acquire `image-cache.lock` (blocking). Re-read the marker under the lock; if it
   is now current, release and return, so a session that waited finds the work
   done.
3. `cachedRunnerImages` lists `mclient.ImageList`. It keeps only references where
   `naming.IsRunnerImageRef(ref)` — the launcher's positional slug-hash ownership
   test — and skips a reference it cannot map to a Docker tag (`runnerImageDockerTag`
   via `naming.ParseImageTag`/`naming.DockerImageRef`; a legacy prefixed or
   foreign ref yields no `(slug, agent)` pair). A failed listing returns its error
   before anything is announced. An empty list — a fresh install, or a cache
   holding only foreign images — has nothing to refresh: the marker is stamped
   silently and the walk ends.
4. Notify (`ui.Infof`) and open a spinner.
5. `refreshRunnerImages` walks the listed references. Per reference:
   - `dclient.ImageInspect(ctx, tag)` succeeds — for a **content-addressed** ref
     (its parsed `ContentID` is non-empty), the tag must still hold the content id
     the ref encodes: `imageContentID(inspect.ID)` equals the parsed `ContentID`.
     A mismatch means a rebuild moved the tag to different bytes, so the entry is
     left in place (never loaded under a ref that encodes a different id),
     retained, and reported only at verbose level; it is neither reloaded nor
     failed, so the marker still stamps. On a match, `reloadRunnerImage` does the
     `ImageSave` then `ImageLoad` sequence under the reference (`EnsureLoaded`'s
     save/close/load order), rewriting the manifest for this ref under the
     current runtime. The save targets the inspected immutable image id, not the
     mutable tag, so a rebuild that retags between the inspect and the save
     cannot load content the ref does not name. A name ref (empty `ContentID`)
     reloads as before. Success appends to `report.Reloaded`.
   - Inspect returns a **Docker not-found** (`docker.IsNotFound`, moby
     `errdefs.IsNotFound`) — the **only** removal rule, gated on ownership:
     `mclient.ImageInspect(ctx, ref)` must report the launcher ownership label
     (`org.agents-sandbox.managed=true`) before `mclient.ImageRemove(ctx, ref, true)`
     drops the entry `EnsureLoaded` would otherwise trust. Success appends to
     `report.Removed`; the normal `ensure-image`/`EnsureLoaded` path reloads or
     rebuilds it later. An entry whose ownership cannot be confirmed — the
     inspect fails, or the label is absent — is retained, not failed, and
     reported at verbose level for `prune`, because a name alone is not an
     ownership record. Force is deliberate and confined to the cache entry: the
     removal fires only on a confirmed-missing Docker image the launcher can prove
     it owns, and leaving the stale entry would keep the marker stale and re-walk
     every run.
   - Any **other** inspect error (daemon restarting, permission, cancellation) or
     a failed save/load/remove — keep the entry and append a `CacheRefreshFailure`
     (the reference and its cause) to `report.Failed`, so the caller's warning can
     name why the multi-GB operation failed, not only which reference did. A
     transient Docker error never removes a valid cached entry.
6. The marker is stamped **only on full success**. If any image failed, or the
   listing failed, or the context was cancelled, the marker is left stale so the
   next run retries. A retained mismatch or an unowned not-found entry is not a
   failure: it does not block the stamp. `RefreshRunnerImages` returns the failed
   references **and their causes** as an error for the caller to warn with; a
   per-image outcome is reported, never returned as an error, so one bad image
   cannot abort the walk.

The pass iterates cached **references**, not Docker tags: each cached runner ref
is re-loaded under its own spelling (content ref, name ref), so every entry
`EnsureLoaded` might return is rewritten. Deduping to one load per Docker tag
would assume the manifest is shared across ref spellings; redundant loads for a
multi-ref image are accepted. The pass is idempotent, so a retry re-loads
already-fixed images too.

`RefreshRunnerImages` composes through `docker.Get()` and `msb.Get()`; the
`image` unit tests drive it directly with doubles, and the refresh reports
through `CacheRefreshUI` (a `termio.Logger` and `termio.SpinnerFactory`).

## Informing the user

The refresh **informs, it does not prompt**, and only when it has a runner image
to refresh: with none cached, as on a fresh install, it prints nothing. There is no valid decline: the
crossing already happened before the refresh could ask, and declining only leaves
the cache that produces the `Not authorized` at create; the refresh is
launcher-owned, local, and touches no user data, matching the silent
`repairRuntime` precedent. A prompt would also have to be skippable for
non-interactive runs, which defeats it.

- Before the work: `ui.Infof("refreshing the runner image cache for the microsandbox update")`.
- Over the loads: a spinner (`"Refreshing runner image cache"`).
- On completion: `ui.Infof("refreshed the runner image cache for microsandbox %s (%d reloaded, %d removed)", ...)`, carrying the counts.
- When an entry was removed because its Docker image is gone: an `ui.Infof` line saying so; the entry is rebuilt on next use.
- On failure: a warning naming each ref **and its cause** (one `ref: cause` clause
  per failure); the session still starts, and the marker stays stale so the next
  run retries.

## Doctor

`checkMsb` (`internal/sandbox/doctor/doctor.go`, `imageCacheMarkerLine`) appends
one line reporting the marker state:

- `image cache current for msb <version>` when the marker names `PinnedRuntimeVersion()`.
- `image cache written by msb <recorded|unknown>; it will refresh on the next sandbox-creating run` otherwise, where a missing or version-less marker reads as `unknown`.

## Test gating and the KVM/docker reproduction

The real-client gate (`msb.IsRealClient()`) keeps mock-driven tests off the real
path; the `image` package unit tests drive `RefreshRunnerImages` with the
msb/docker doubles for the marker, lock, and walk rules, and a `cmd` test asserts
the predicate and the preflight call.

The end-to-end crossing is proven on a KVM host or in a nested-virt sandbox (excluded from `make check` via
the `msb` build tag; it needs the docker daemon and the microsandbox runtime):

```
CGO_ENABLED=1 go test -tags msb ./internal/sandbox/image/ -run TestImageCacheCrossingRepro -v
```

It builds a tiny image, loads it into the microsandbox cache under a runner
content ref, strips `pull_auth` from the cached manifest to reproduce a
v0.7-written manifest, asserts the create fails with `Not authorized`, runs
`RefreshRunnerImages`, and asserts the registry-resolution failure is gone
(the scratch rootfs cannot boot, so a later failure unrelated to resolution is
tolerated).

## Invariants

- The refresh is keyed on the exact `PinnedRuntimeVersion()`, never a major.minor line — a within-line manifest change must still refresh.
- The marker is launcher bookkeeping in the private runtime home (`<MSBHome>/.agents-sandbox`), not launcher state; no `RootState` field, no schema bump.
- A content ref is reloaded only when the Docker tag's image id still matches the id the ref encodes; a mismatch retains the entry and is not reported as reloaded.
- The refresh force-removes a confirmed-missing Docker image only when the cached entry carries the launcher ownership label; an unowned or unreadable entry is retained for `prune`, not failed.
- The refresh is the **only** destructive action on a confirmed-missing Docker image; every other failure keeps the entry.
- The marker is stamped only on full success; a partial pass leaves it stale for a retry. A retained mismatch or unowned entry is not a partial pass and does not block the stamp.
- The refresh is launcher-owned, local, and silent: inform, never prompt, and never abort the command. A cache without runner images is stamped without any output.
- The private home is unconditional (`configpaths.MSBHome()`); the refresh never reads or writes the user's own `~/.microsandbox`.
