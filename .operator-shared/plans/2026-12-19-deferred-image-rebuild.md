---
description: 'Design for deferred runner-image rebuilds (#187, #1104): split image planning from materialization, add a shared now/background/keep disposition, and extend maintenance.Group to finish background builds after session exit with a user notice and Ctrl-C cancellation.'
read_if: 'Implementing #187 or #1104; changing PlanImage/BuildImage, the pre-build reconnect decision, promptUpgrade or image.rebuild, maintenance.Group drain/outliving tasks, post-session image build continuation, or pending-image prune retention.'
---

# Deferred runner-image rebuilds (#187, #1104)

Issue #187 asks to stop building the runner image before knowing whether a running
project VM will be recreated, and to offer reconnect, rebuild-and-switch, or
reconnect-now-plus-background-build. Issue #1104 asks for a background rebuild that
outlives the session so the next start adopts it, without turning every stale silent
trigger into a blocking rebuild.

This design resolves both with one mechanism: the image is **materialized** only
when the session actually needs it, and a stale image may instead be **deferred**
into the existing `maintenance.Group` as a post-session task that builds and loads
the replacement while the user can still cancel it with Ctrl-C.

## Intent

- A reconnect to a running project VM should not wait for a Docker build when the
  VM can keep serving its current image.
- A deferred rebuild must be usable on the next start: it must survive the agent
  session ending, not be cancelled by the group's bounded drain.
- The user must be told what is still running after the session exits, and must be
  able to stop it with Ctrl-C without corrupting an attached session or failing the
  run non-fatally.
- One decision model serves the agent upgrade prompt and the silent stale-image
  triggers; the repair logic is split once into plan/materialize rather than per
  feature.

## Goals

- Split `image.EnsureImage` into a no-build plan and a materializer.
- On interactive `run`/`shell`, detect a stale image while the current image is
  present and an active project VM can be kept on it, then offer:
  1. reconnect on the current image without rebuilding;
  2. rebuild now and switch;
  3. reconnect now and rebuild + load in the background, adopted on the next start.
- Add "rebuild in background" to the agent upgrade prompt, and a configurable
  `image.rebuild` disposition for silent stale triggers.
- Extend `maintenance.Group` with long-running (outliving) tasks: they keep running
  after the attach returns, print a notice, wait until complete, and cancel on
  Ctrl-C. Existing bounded tasks keep their current 5s/2s drain contract.
- Preserve the existing next-start adoption path: Docker tag moves only on success;
  next start sees the new digest, reconfigures the VM, and runs the existing
  home-volume image-change handling.

## Non-goals / anti-goals

- No detached child process, daemon, or cross-process job manager. The same
  launcher process stays alive past the agent attach until the long task finishes
  or is cancelled.
- No deferring the initial build when no runner image exists, and no moving VM
  start off the critical path.
- No change to the rebuild-decision inputs (`buildReasons`, `dockerfile-id`, host
  uid/gid, base comparison, provenance) or to Docker tag naming.
- No new home-volume behavior; the next start's `ResolveHomeAction` is the same
  path as declining an upgrade today.
- No background rebuild for `build`/`image build`, `agent`, `image inspect`,
  volume commands, or `--dry-run-vm`; explicit `--rebuild` always builds now.
- An anti-goal is letting a failed or cancelled background build alter the
  session's exit status or touch the running VM.

## Constraints

- **Single terminal writer.** No background task output may reach the terminal
  while the attach owns it. Tasks write to the existing per-task recorder; replay
  happens only after attach returns. The post-session notice is printed only once
  the TUI has closed.
- **Locks.** `ensure-vm.lock` guards VM create/start/destroy and `image-cache.lock`
  guards the runtime cache refresh; neither serializes two runner-image builds or
  keeps `ensure-vm.lock` free. Add a per-`(slug, agent)` image build lock.
  Lock order is `ensure-vm.lock` → `image-build.lock`; a background builder holds
  only `image-build.lock` and never takes `ensure-vm.lock`.
- **Atomic tag visibility.** `docker build -t <stable tag>` moves the tag only on
  success. The running VM uses its old content-addressed msb ref, so the stable
  Docker tag may move while the VM serves the old image. No staging tag is needed
  when every launcher build path takes the per-key build lock.
- **Outliving group context.** `maintenance.Group` already starts tasks under
  `context.WithoutCancel(ctx)`; the post-session wait must install its own
  SIGINT/SIGTERM handling so the first Ctrl-C after attach cancels the long tasks,
  while Ctrl-C during attach still ends the attach as today.
- **Process lifetime.** "Outlives the session" means the agent session, not the
  launcher process. The shell prompt waits after the session ends until the build
  finishes or the user presses Ctrl-C. A killed process loses the build, but the
  old Docker tag remains valid and the next start retries according to the trigger.

## Approaches considered

1. **Detached self-exec worker with job/status files** (initially proposed).
   Survives the launcher process and returns the shell prompt immediately, but adds
   a hidden job command, serialized job spec, status/log files, cross-process
   failure reporting, and another prune/stale-job lifecycle. Rejected: the user
   chose extending `maintenance.Group` instead, keeping cancellation and output in
   one process.
2. **In-process bounded drain only** (status quo `maintenance.Group`).
   Reuses the group but cancels the build after the drain timeout, so a build does
   not survive session exit and cannot reliably satisfy #1104. Rejected.
3. **Foreground gating only.** Splits plan/build and offers reconnect/rebuild but
   leaves background rebuild session-scoped or absent. Smaller, but does not give
   the next-start adoption result of #1104. Rejected.
4. **Chosen: extended `maintenance.Group` with post-session wait.** One process,
   no job files, Ctrl-C cancellation. The cost is a waiting shell prompt after the
   session exits; accepted to avoid a cross-process job lifecycle and because the
   build is visible and cancellable.

## Design

### 1. Split image planning from materialization

`image` gains a `Plan` value and two entry points:

- `PlanImage` resolves/defer-resolves the target version, renders the Dockerfile,
  computes the content identity/source signature, and inspects the local Docker
  tag to produce `NeedsBuild` and `Reasons` without building or contacting the
  network. It also carries the existing image's `ImageInfo` when the tag exists
  (digest, content ref/identity, env, label agent version), so a deferred run can
  serve that image.
- `BuildImage` materializes a plan (resolves the base digest, assembles CA files
  and build args, builds from the plan's rendered snapshot, inspects the result)
  and returns the new `ImageInfo`. A background plan snapshots the approved build
  inputs (rendered Dockerfile, version, docker setting, cache/CA paths, project
  bind root) rather than re-reading project config at build time; the worker uses
  the snapshot so an edit or trust-sensitive project change made during the
  session cannot be applied without approval.
- `EnsureImage`/`image.Build` remain the eager composition used by `build`,
  `agent`, `image inspect`, volume commands, and `--dry-run-vm`.
- `EnsureLoaded` remains the separate lazy msb load; the background materializer
  calls it after the build so next start does not pay the import.

The lifecycle order changes only enough to decide before building. When the local
runner image is absent, materialize immediately as today. When it is present,
run the plan and a preliminary reconfig assessment against that current image
before materializing. The final reconfig decision and home action are still owned
by the existing `plan-reconfig` stage: if the chosen disposition is `now`, the
plan is materialized and the final reconfig is computed against the new image;
if it is `background` or `keep`, the final reconfig is computed against the
current image (the VM is kept/reconnected, and the new image is not "desired" for
this run). `--dry-run` remains read-only and reports the build decision as today.

### 2. One disposition model

A single resolved value describes what this run does with a stale target:

- **`now`** — materialize synchronously, then continue with the new image. This is
  the behavior for an absent image, a VM that must recreate for non-image changes,
  non-interactive runs (unless explicitly configured to background), an explicit
  `--rebuild`, and all non-`run`/`shell` commands.
- **`background`** — keep the current image for this run, reconnect/attach, and
  register a post-session group task that builds the target snapshot and loads it
  into microsandbox under its new content ref. The next start adopts it normally.
- **`keep`** — reconnect on the current image and skip the rebuild this run only;
  the next run evaluates the stale image again. `keep` is a per-run disposition,
  not an `image.rebuild` config value and not something "remember" writes.

Eligibility for `background`/the pre-build dialog is strict: the current Docker
image must exist, the project VM must be **running**, and the reconfig decision on
the current image must not require a VM recreate (a daemon restart for an agent
config change is still allowed). The preliminary reconfig assessment includes the
existing memory/disk raise offers, so accepting a raise that would force a
recreate makes the path ineligible and resolves the disposition to `now`; a
background choice is never combined with a recreate on the old image. A
cold/stopped VM would otherwise boot on the old image and recreate again on the
next start, so it materializes now. This keeps #187's reconnect path honest and
prevents double VM boots.

Triggers share the disposition:

- **Agent upgrade (`promptUpgrade`).** Keep Rebuild now / Keep / Quit; add
  "Rebuild in background (use next start)" only when the eligibility above holds
  (an existing image the running VM can keep). A background upgrade returns the
  current image for this run and the newer version as the background target; the
  current run's `ensure-home` records the current image's label version, and next
  start's normal label recovery records the new one. The prompt still claims the
  release in `offered_versions` as today so concurrent runs do not both prompt;
  when a background upgrade fails or is cancelled, the launcher releases that
  release's offered claim (through the locked state transaction, preserving the
  other fields) so the next start offers it again. A successful background build
  keeps the claim. Non-interactive upgrades keep the current behavior (inform and
  keep).
- **Silent stale triggers** (project Dockerfile, base image, host uid/gid, tool
  version, docker-in-docker/compose settings). New key `image.rebuild` with values
  `now | background | ask`, shipped default `ask` for the eligible interactive
  reconnect path; `ask` falls back to `now` non-interactively and whenever the
  path is ineligible. `now` preserves today's behavior; `background` defers
  without prompting (also valid for `--serve-only` when the VM is eligible);
  `ask` shows one pre-build dialog naming the build reasons and offering:
  1. Rebuild now and switch
  2. Reconnect now; rebuild in background (use next start)
  3. Reconnect now; skip this rebuild
  Answer 3 is per-run only: `keep` is not an `image.rebuild` value and is not a
  remembered answer, so a skip cannot suppress silent stale rebuilds indefinitely.
  After answers 1 or 2, offer "remember this answer" using the existing
  `WriteSetting`/config-layer rules (write `image.rebuild` to the user config
  layer unless a project config or env override would make it ineffective). Do not
  grow per-trigger prompts; the single dialog exists only when a stale image meets
  the reconnect eligibility.
- **Explicit flags and pins.** `--rebuild` never asks or backgrounds; an explicit
  `--agent-version` pin whose value differs from the current image is an explicit
  user request and materializes `now` (it does not participate in `ask` or
  `background`). `--no-rebuild` keeps today's reuse-with-warning path;
  `--dry-run`/`--dry-run-vm` stay preview/eager.

Eligibility is evaluated against the final desired VM configuration, after the
resource-limit raise offers the planning stage may accept. Accepting a memory or
disk raise that makes the plan require a VM recreate makes the run ineligible for
`background`; the disposition matures as `now` and no background task is
registered. The group is not started until `PrepareSandbox` returns, so the
background job is registered only after this final check confirms the VM is kept.

The dialog/prompt is presented before any build starts, outside `ensure-vm.lock`
as an advisory decision. `ensure-vm` still re-checks the VM handle under its lock
as today; if the VM disappeared or was replaced, the normal rerun/error path
applies rather than silently creating a VM for a stale plan.

### 3. Extended `maintenance.Group`

`maintenance.Group` gains task lifetime metadata rather than a second scheduler:

- **Bounded tasks** (existing `prune`): unchanged. `Drain` waits `drainTimeout`,
  cancels, waits `cancelGrace`, replays captured output, and reports a task that
  outlived the bound.
- **Outliving tasks** (background image build/load): registered before
  `Group.Start` through the same registrar. `PrepareSandbox` registers the job
  through an injected maintenance registrar on `RunOptions` once it resolves the
  `background` disposition; `session` starts the group after prepare returns, as
  it does today for prune. Tasks still never write to the terminal directly.
- **Post-session drain.** When `Drain` runs after the attach returns:
  1. bounded tasks finish under the existing timeout/cancel rules;
  2. if any outliving task is still running, print one notice through the real UI
     naming the task and that Ctrl-C cancels it and keeps the current image;
  3. wait for the outliving tasks to complete, with SIGINT/SIGTERM cancelling the
     group context; on cancellation report a non-fatal "cancelled; kept current
     image" warning;
  4. replay all task output in registration order and report failures as
     non-fatal `maintenance:` warnings. The session's exit status is never changed.
- If an outliving task already finished while the session was attached, no
  notice/wait happens; its captured result is replayed normally at drain.
- If the user cancels, the build/load context is cancelled. A failed or cancelled
  build leaves the old Docker tag untouched. A failed/cancelled msb load must not
  leave a content-addressed ref that `EnsureLoaded` later trusts as complete:
  remove the newly created target ref best-effort on load failure/cancel, and the
  next start reloads under the normal path if it is still missing.

### 4. Background materialization and adoption

The background task runs `BuildImage` on the snapshotted plan followed by
`EnsureLoaded` for the target. It performs no VM operations and no `HomeState`
writes; the next start remains the single writer of adoption state.

- **Next-start adoption.** On the next `run`/`shell`, `PlanImage` sees the stable
  Docker tag now carries the new source signature/content digest, so
  `NeedsBuild` is false. The final reconfig compares the persisted
  `HomeState.ImageDigest` (still the old digest) with the new image digest,
  recreates the VM, and runs `ResolveHomeAction` exactly as for a declined-then-
  accepted upgrade today. `EnsureLoaded` finds the content ref already cached from
  the background load, so the start pays no import. `agent_version` follows the
  new image label in `ensure-home`/label recovery as usual.
- **One build per key.** Add `image-build.lock` under the existing per-key lock
  directory (`state.ProjectVMLockDir(key)` / locks tree). Every launcher build and
  background materialization for that `(slug, agent)` takes it exclusively,
  re-runs the build decision under the lock, and skips the build when the desired
  image is already current. `EnsureLoaded` for a newly created VM takes the same
  lock while loading; background never takes `ensure-vm.lock`, so there is no lock
  cycle. A foreground build waits for an in-progress background build and then
  re-checks instead of building twice.
- **Prune retention of a built-but-not-adopted image.** Auto-prune must not
  reclaim an in-progress or built-but-not-adopted background image. Persist a
  small pending-image marker for the key before the background task starts, as a
  reservation carrying the target source signature, key, and created time (no
  content ref/digest is known yet); update it atomically after the Docker build
  with the target identity/content ref/digest, and clear it on adoption, failure,
  cancellation, supersession by a newer desired source, or expiry with the prune
  age. It is a keyed sidecar under the state tree rather than a new `HomeState`
  field, avoiding a schema bump and preserving the `ImageDigest` invariant.
  Prune treats a reservation as keeping the key's runner images (the liveness
  table's key-retention shape), treats a pending ref as live/retained, and defers
  the native msb image-data prune while either exists and is not held by a VM.
  The Docker tag itself protects the built Docker image from dangling removal.
  Adoption clears the marker only after a VM actually uses the target digest, not
  merely when a plan reads the new tag. A marker left by a killed process expires
  like any other pending reservation.
- **No tag staging.** Because the per-key build lock serializes launcher builds
  and Docker moves the stable tag only on a successful build, a staging tag adds
  no protection against a concurrent launcher run. External `docker` use is
  outside the launcher contract.

### 5. Failure and reporting

- Build failure: warning with the existing build-failure tail/classification
  (non-fatal), old tag intact, next run's normal decision retries according to the
  trigger/policy. No `HomeState`/pending success marker is written.
- Load failure/cancel after a successful build: the new Docker tag is valid; the
  warning is non-fatal and the next start loads lazily if needed (after cleanup of
  the incomplete new ref).
- User cancellation after session exit: same old-tag guarantee, warning names the
  cancel, session exit code unchanged.
- Losing the process to SIGKILL/terminal close: old tag intact; partial Docker
  layer cache is harmless; next start evaluates the image decision from local
  state and rebuilds as needed.

## What is left to the builder

- Exact stage IDs/trace order in `internal/sandbox/lifecycle` after splitting
  plan/materialize and the preliminary reconfig check; update the trace/spec
  tests and `specs/vm/lifecycle.md` accordingly.
- Exact shape of the plan snapshot/serialization shared by foreground and
  background materialization; keep `EnsureImage`/`Build` eager callers unchanged
  in behavior.
- Whether the pending-image marker lives as a state sidecar or another lock-tree
  marker, and its exact expiry/reconciliation rules against `ImageReferences`
  and `prune`'s liveness table.
- Registering the background task via `RunOptions` and updating `cmd` drain
  call sites to pass the post-session cancellation context; keep `--dry-run`
  report-only behavior and serve-only semantics pinned by tests.
- Config validation/UI wording for `image.rebuild`, the remember-answer write
  path, the dialog's default choice, and docs updates (runner image guide,
  configuration launcher table, CLI help/changelog).

## Acceptance tests

- `PlanImage` performs no build/network and returns current image info + reasons;
  `BuildImage` builds from the snapshot; eager callers and `--dry-run` behavior
  are unchanged.
- Disposition: absent image, non-image recreate required, stopped/no running VM,
  non-interactive, `--rebuild`, and `--no-rebuild` never prompt or background;
  eligible running kept VM honors `now`/`background`/`ask` and remembers the
  answer through the correct config layer; upgrade prompt offers background only
  when eligible.
- Outliving group: a task that finishes during the session replays after exit; a
  task still running prints the notice and waits; Ctrl-C cancels it, leaves the
  old tag/Docker state intact, warns non-fatally, and preserves session exit
  status; bounded tasks still time out as before; registration output order stays
  deterministic.
- Adoption: background build+load followed by the next run sees the new image,
  does not rebuild or reimport, recreates the VM, runs the existing home-volume
  policy, updates agent version, and clears the pending marker.
- Concurrency: two sessions for one key produce one build; foreground build after
  a background build re-checks under the lock; no `ensure-vm`/`image-build` lock
  cycle or prune race; cancelled load does not leave a trusted incomplete ref.
- Prune: pending image survives auto-prune until adoption/expiry; native msb
  prune defers while it is retained; superseded pending marker does not pin an
  older ref.
