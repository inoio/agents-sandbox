---
description: 'TDD implementation plan for #187/#1104 deferred runner-image rebuilds: split PlanImage/BuildImage, outliving maintenance.Group tasks with Ctrl-C, pending-image retention, background materialization, prepare disposition/policy, and upgrade prompt background choice.'
read_if: 'Executing #187/#1104 from the 2026-12-19 deferred-image-rebuild design; changing image plan/build seams, maintenance.Group task lifetimes, pending-image markers, image.rebuild, or background upgrade handling.'
---

# Deferred Runner-Image Rebuilds Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Implement #187 and #1104 so a stale runner image can be deferred into a post-session background build and adopted on the next start without blocking a running VM reconnect.

**Architecture:** Split `image` into a no-build `PlanImage` and a locked, rechecking `BuildImage`; extend `maintenance.Group` with outliving tasks that survive the attach, announce themselves, and cancel on Ctrl-C; persist a pending-image marker that prune honors; wire a shared now/background/keep disposition into `prepare` and the upgrade prompt.

**Tech Stack:** Go 1.27, Cobra/Viper, Docker API, microsandbox SDK, flock (`internal/hostlock`), TOML/YAML-free YAML state helpers (`go.yaml.in/yaml/v4`), `termio` UI seam.

**Spec:** `.operator-shared/plans/2026-12-19-deferred-image-rebuild.md`

## Global Constraints

- No detached child process, daemon, or job files: the same launcher process waits after the session exits until the background task completes or Ctrl-C cancels it.
- `ensure-vm.lock` → `image-build.lock` is the only lock order; a background materializer takes only `image-build.lock` and never `ensure-vm.lock`.
- Keep the stable Docker tag; no staging tag. A build may move it only on success; background load uses the content-addressed msb ref.
- Never write background task output to the terminal while attach owns it: tasks receive only `termio.Reporter`, and replay/wait happens after attach returns.
- `image.rebuild` values are `now | background | ask` (default `ask` for eligible interactive reconnect; `now` non-interactively and on ineligible paths). `keep` is a per-run disposition, never a config value or remembered answer.
- `--rebuild`, an explicit `--agent-version` pin that changes the image, and `--dry-run-vm` build now. `--no-rebuild` keeps its reuse behavior.
- Background image work does not mutate `HomeState`, except an explicit background-upgrade failure/cancel releasing its own `offered_versions` claim through `state.WithHomeState`.
- No pending-image field in `HomeState`; use the keyed pending-image sidecar and keep `HomeStateSchema` unchanged.
- `--dry-run` remains read-only, mutation-free, and network-free.

## Review Focus

These five conditions are the most likely to break the user-facing contract; each is pinned by a test in the named task:

1. A concurrent foreground/background build or prune sees a moved Docker tag or incomplete msb ref and reuses/removes the wrong content — Task 1 lock/recheck tests, Task 3 prune tests, Task 4 cleanup tests.
2. Ctrl-C during attach is eaten by post-session drain, or post-session Ctrl-C fails to cancel a waiting build and does not preserve the session exit status — Task 2 timing/cancel tests, Task 5 cmd wiring test.
3. A failed or cancelled background agent upgrade leaves the release marked offered, so the user is never prompted again — Task 6 release-claim tests.
4. Eligibility is computed before a memory/disk raise or VM replacement and then recreates the VM on the old image (or applies a stale plan to a new VM) — Task 5 eligibility/fallback tests.
5. A killed process leaves an unreadable/stale pending marker that either prunes a fresh build or pins an old image forever — Task 3 marker/expiry tests, Task 4 failure/cancel tests.

---

### Task 1: Plan Image and Build Image Seams with a Per-Key Build Lock

**Files:**
- Create: `internal/sandbox/image/plan.go`
- Create: `internal/sandbox/image/plan_test.go`
- Create: `internal/sandbox/state/imagebuildlock.go`
- Create: `internal/sandbox/state/imagebuildlock_test.go`
- Modify: `internal/sandbox/image/build.go`
- Modify: `internal/sandbox/image/load.go`
- Modify: `internal/sandbox/image/base_digest.go`
- Modify: `internal/sandbox/image/docker_build.go`
- Create: `internal/termio/progress.go`
- Create: `internal/termio/progress_test.go`

**Interfaces:**
- Consumes: existing `buildPlan`, `buildDecision`, `buildReasons`, `planRunnerImage`, `buildFromPlan`, `initialBuildVersions`, `inspectRunnerImage`, `ImageInfo`, `BuildOptions`, `EnsureLoaded`, `state.ProjectVMLockDir`.
- Produces:
  - `termio.Progress` (`Logger` + `SpinnerFactory`) and `termio.BackgroundProgress(r termio.Reporter) termio.Progress` (no spinner frames; `Info`/`Info`f map to `Verbose`/`Verbose`, `Warn`/`Warn`f to `Warn`, `Error`/`Error`f to `Warn`, `Verbose`/`Verbose`f to `Verbose`).
  - `image.ImagePlan` with exported `Tag`, `AgentName`, `AgentVersion`, `DockerfileID`, `NeedsBuild`, `Reasons`, `Current ImageInfo`, `HasCurrent bool`, and unexported snapshot fields.
  - `image.PlanImage(ctx context.Context, dclient docker.Client, a agent.Agent, projectDockerfile []byte, projectSlug string, buildOpts BuildOptions, ui termio.Logger) (ImagePlan, error)`
  - `image.BuildImage(ctx context.Context, dclient docker.Client, plan ImagePlan, ui termio.Progress) (ImageInfo, error)` — acquires the key's image-build lock, re-runs `buildDecision` against the snapshot's tag/dockerfile-id/identity, skips the build if already current, otherwise calls `buildFromPlan`, and returns the inspected `ImageInfo`.
  - `state.ImageBuildLockName = "image-build.lock"`, `state.AcquireImageBuildLock(k Key) (func(), error)` in `state.ProjectVMLockDir(k)`; the non-blocking lock helper stays unexported and test-only callers use it inside package `state`.
  - `image.EnsureImageWithClient` composes `PlanImage` + `BuildImage` (no build when `plan.NeedsBuild` is false; return `plan.Current`).
  - `image.EnsureLoaded` and `image.Build` use `termio.Progress`; `EnsureLoaded` acquires `state.AcquireImageBuildLock` keyed by `info.Identity.Slug`/`Agent` around cache check + load.

- [ ] **Step 1: Write failing tests for plan/build split and lock behavior**

In `image/plan_test.go`, add tests with the existing docker mocks:
- `TestPlanImageReportsCurrentInfoWithoutBuilding`: seed an inspected image whose labels match `plan.dockerfileID`/identity; `PlanImage` returns `NeedsBuild=false`, `HasCurrent=true`, the current digest/Ref/AgentVersion/Env, and the docker mock records zero build calls.
- `TestPlanImageReportsMissingImageNeedsBuild`: empty inspect returns `NeedsBuild=true`, `HasCurrent=false`, reasons `["runner image not present locally"]`.
- `TestBuildImageRechecksUnderLockAndSkipsConcurrentBuild`: plan says `NeedsBuild=true`; between `PlanImage` and `BuildImage`, the mock inspect returns the now-matching image; `BuildImage` does not build and returns the current `ImageInfo`.
- `TestBuildImageBuildsSnapshotFromPlan`: changing `opts`/project Dockerfile after `PlanImage` does not alter the build; the mock sees the plan's rendered Dockerfile/version and the returned info carries the new digest/content ref.
- `TestBackgroundProgressNeverSpins`: a build through `BackgroundProgress` records no spinner calls and records build info at verbose/recorded level; a warning goes to reporter warnings.

In `state/imagebuildlock_test.go`:
- `TestImageBuildLockSerializesSameKeyAndAllowsOtherKeys`: same key's second non-blocking `lockImageBuild` is false while held; another agent/slug key succeeds; release admits the waiter.
- `TestImageBuildLockUsesNeverDeletedLocksTree`: the lock file is `ProjectVMLockDir(k)/image-build.lock` and survives `state.KeyDir(k)` removal.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image ./internal/sandbox/state ./internal/termio -run 'TestPlanImage|TestBuildImage|TestBackgroundProgress|TestImageBuildLock' -v`
Expected: compile failures for `ImagePlan`, `PlanImage`, `BuildImage`, `BackgroundProgress`, and the lock APIs.

- [ ] **Step 3: Implement the seams**

Add `termio.Progress`/`BackgroundProgress` in `internal/termio/progress.go`; switch `buildDockerImage`, `resolveBaseDigest`, `buildFromPlan`, `BuildImage`, `EnsureLoaded` to accept `termio.Progress` (existing callers pass the `termio.UI` unchanged). Implement `ImagePlan`/`PlanImage` in `image/plan.go` by extracting the render/decision/inspect portion of `EnsureImageWithClient` and storing the resolved snapshot (`buildPlan`, `BuildOptions`, agent, project slug); implement `BuildImage` with the lock, recheck, build, and inspect. Move `EnsureImageWithClient` to compose them. Add the lock helpers in `state/imagebuildlock.go` mirroring `projectvmlock.go`'s absolute-path guard and flock seams. Wrap `EnsureLoaded`'s existing candidate/load body with the key's build lock. Keep `EnsureImageWithClient`'s behavior for existing callers (`build`, volume ops, tests) unchanged.

- [ ] **Step 4: Run the focused and existing image/state tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image ./internal/sandbox/state ./internal/termio`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image internal/sandbox/state/imagebuildlock.go internal/sandbox/state/imagebuildlock_test.go internal/termio/progress.go internal/termio/progress_test.go
git commit -m "refactor(image): split plan and materialize with per-key build lock"
```

---

### Task 2: Outliving Maintenance Tasks and Post-Session Drain

**Files:**
- Modify: `internal/maintenance/group.go`
- Modify: `internal/maintenance/group_test.go`
- Modify: `cmd/agents-sandbox/commands_cli.go`
- Modify: `cmd/agents-sandbox/cli_maintenance_test.go`

**Interfaces:**
- Consumes: `termio.Reporter`, existing `maintenance.Group.Register/Start/Drain`, cmd's two `group := maintenance.New(ui)` call sites and `opts.StartMaintenance`.
- Produces:
  - `func (g *Group) RegisterOutliving(name string, run func(context.Context, termio.Reporter) error)`
  - `func (g *Group) Drain(ctx context.Context)` (replaces no-arg `Drain`; bounded tasks keep 5s/2s drain, outliving tasks are not cancelled by the bounded timeout; when an outliving task is still running after bounded drain, `ui.Outf("background maintenance still running: <names> (press Ctrl-C to cancel)")`, then wait until done or `ctx.Done()`, cancelling only outliving tasks on `ctx.Done()`).
  - `drainMaintenance(group *maintenance.Group)` in `cmd/agents-sandbox/commands_cli.go`: builds `signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)`, calls `group.Drain(ctx)`, stops signals; used by both `run` and `shell` after `sessionRun` returns. Preview keeps `group.Drain(ctx)` with the command context.

- [ ] **Step 1: Write failing tests for outliving drain semantics**

In `maintenance/group_test.go` (update existing `Drain()` calls to `Drain(context.Background())`):
- `TestGroupOutlivingTaskFinishingDuringSessionReplaysWithoutWaiting`: register outliving task blocked until a channel closes; start; `Drain(ctx)` in goroutine waits without notice; close channel; drain returns; output appears in registration order with no "still running" notice.
- `TestGroupOutlivingTaskSurvivesSessionAndAnnouncesWait`: register outliving task that blocks; start; call `Drain(ctx)` in goroutine with cancellable ctx; assert the mock reporter received the "still running" notice naming the task; close task; drain returns and replays its output; no failure warning.
- `TestGroupDrainCancelsOutlivingTaskOnContextCancel`: outliving task blocks on `ctx.Done()`; cancel the drain context after the notice; `Drain` returns; task context is cancelled; reporter contains a non-fatal cancelled/did-not-finish warning; a normal task error elsewhere does not change return (Drain has no error).
- `TestGroupBoundedTaskTimeoutDoesNotCancelOutlivingTask`: one bounded task blocks past `drainTimeout`, one outliving task remains blocked; advance/shorten package timeout seams; after bounded timeout the bounded task's context is cancelled while the outliving task stays live until drain ctx is cancelled.

In `cmd/agents-sandbox/cli_maintenance_test.go`:
- `TestRunAndShellDrainMaintenanceWithSignalContext`: use the existing run/shell harness with a registered outliving task stub; verify the task continues after the session returns, the notice is printed, and a cancelled drain context does not turn the command into an error (session exit status preserved). Use package seams rather than real sleeps where possible.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/maintenance ./cmd/agents-sandbox -run 'TestGroupOutliving|TestGroupDrainCancels|TestGroupBoundedTaskTimeout|TestRunAndShellDrainMaintenance' -v`
Expected: compile failure for `RegisterOutliving`/new `Drain` signature.

- [ ] **Step 3: Implement task lifetimes and drain**

Give each task its own `context.CancelFunc` and `outliving bool`. `Start` derives per-task contexts from `context.WithoutCancel(ctx)`. `Drain(ctx)` waits only for bounded tasks up to `drainTimeout`, cancels bounded tasks on timeout, announces remaining outliving tasks, waits for them or `ctx.Done()`, cancels outliving on `ctx.Done()`, then waits `cancelGrace` and replays all task recorders in registration order. Keep existing messages for bounded-task timeout/error/panic; add a non-fatal cancellation warning that names the task without claiming failure. Update `cmd` call sites to `drainMaintenance`; preview keeps `group.Drain(ctx)`.

- [ ] **Step 4: Run maintenance and maintenance cmd tests**

Run: `go test -tags microsandbox_ffi_path ./internal/maintenance ./cmd/agents-sandbox -run 'TestGroup|TestRunAndShellDrainMaintenance|TestRunShellRecordTheLifecycleTrace' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/maintenance cmd/agents-sandbox/commands_cli.go cmd/agents-sandbox/cli_maintenance_test.go
git commit -m "feat(maintenance): support post-session outliving tasks with cancellation"
```

---

### Task 3: Pending-Image Marker and Prune Retention

**Files:**
- Create: `internal/sandbox/state/pending_image.go`
- Create: `internal/sandbox/state/pending_image_test.go`
- Modify: `internal/sandbox/pruning/liveness.go`
- Modify: `internal/sandbox/pruning/images.go`
- Modify: `internal/sandbox/pruning/images_test.go`

**Interfaces:**
- Consumes: `state.KeyDir(k)`, `atomicwrite.WriteFile`, `state.Key`, `PruneState`, `keepImage`, `PruneImages`, `nativePruneSpares`, `pruneDockerImages`, `buildPruneState`.
- Produces:
  - `state.PendingImage` fields `Owner`, `Status`, `SourceSignature`, `Trigger`, `AgentVersion`, `Digest`, `Ref`, `CreatedAt`; constants `PendingImageStatusBuilding = "building"`, `PendingImageStatusBuilt = "built"`, `PendingImageStatusLoaded = "loaded"`; `ErrPendingImageNotFound`, `ErrPendingImageOwnerMismatch`.
  - `state.PendingImagePath(k Key) string` (`KeyDir(k)/pending-image.yaml`), `state.WritePendingImage(k Key, p PendingImage) error`, `state.ReadPendingImage(k Key) (PendingImage, error)`, `state.UpdatePendingImageOwned(k Key, owner string, mutate func(*PendingImage) error) error` (takes the key's home lock, rejects a missing marker with `ErrPendingImageNotFound` or another reservation's owner with `ErrPendingImageOwnerMismatch`, writes atomically), `state.ClearPendingImageOwned(k Key, owner string) error` (removes only the owned marker; missing or another owner is a no-op), `state.PendingImages() (map[Key]PendingImage, error)` (walk the state root for `pending-image.yaml`, fail on unreadable/unparsable files). Background materializations stamp a unique `Owner` on their reservation and update/clear conditionally on it; prepare/prune read-then-clear paths pass the inspected owner.
  - `pruning.PruneState` adds `PendingImages map[state.Key]state.PendingImage`; `buildPruneState` loads `state.PendingImages()` (error propagates). A pending marker is live while `Age > 0` and `CreatedAt` is non-zero and within `Age`; expired markers are ignored for retention and cleared by non-dry-run prune.
  - `PruneImages` retains all runner refs of a key with a `building` pending marker (and skips `pruneDockerImages` for that pass when any live `building` marker exists); retains the pending `Ref` for `built`/`loaded`; disables the native msb image prune while any live pending marker exists. Dry-run reports/counts without clearing markers or mutating images.

- [ ] **Step 1: Write failing marker and prune tests**

In `state/pending_image_test.go`:
- `TestPendingImageRoundTripsBuildingBuiltLoaded`: write/read each status, assert fields and `PendingImagePath` under `KeyDir`; `ClearPendingImageOwned` twice is a no-op.
- `TestPendingImagesListsAllKeysAndFailsClosed`: seed two keys/deleted state dir; list returns both; corrupt YAML returns an error; a missing root returns an empty map.
- `TestUpdatePendingImageOwnedPreservesFieldsAndRejectsMissing`: update one field through the home lock under the marker's owner; other fields survive; updating a missing marker returns `ErrPendingImageNotFound` and creates no file, and a different owner returns `ErrPendingImageOwnerMismatch` without a write.
- `TestPendingImageDoesNotChangeHomeStateSchema`: write a marker, write/read a `HomeState`, assert schema remains `HomeStateSchema` and fields survive.

In `pruning/images_test.go`:
- `TestPruneImagesRetainsBuildingKeyImagesAndSkipsDockerSweep`: a live `building` marker keeps an old ref for its key and makes `PruneImages` skip Docker dangling removal; another key's image is still removed.
- `TestPruneImagesRetainsBuiltAndLoadedPendingRef`: only the pending `Ref` is retained; another aged ref of the same key is reclaimed.
- `TestPruneImagesExpiresOldPendingMarker`: marker older than `Age` stops retaining; non-dry-run clears it; dry-run leaves the file.
- `TestPruneImagesDefersNativePruneWhilePendingMarkerLive`: native `ImagePrune` is not called while any live pending marker exists; called once markers are gone/expired.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/state ./internal/sandbox/pruning -run 'TestPendingImage|TestPruneImagesRetainsBuilding|TestPruneImagesRetainsBuilt|TestPruneImagesExpiresOld|TestPruneImagesDefersNative' -v`
Expected: compile failure for pending APIs and missing prune behavior.

- [ ] **Step 3: Implement the marker and prune integration**

Write the sidecar with `atomicwrite.WriteFile` and a small YAML envelope; do not bump `HomeStateSchema`. Load markers in `buildPruneState`, filter expired markers, and clear expired files only when `!dryRun` (keep dry-run read-only). Add pending-image retention checks in `keepImage` and gate `pruneDockerImages`/native prune on live markers. Keep `PruneState` zero-value safe for existing tests (`nil` maps).

- [ ] **Step 4: Run state and pruning tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/state ./internal/sandbox/pruning`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/state/pending_image.go internal/sandbox/state/pending_image_test.go internal/sandbox/pruning/liveness.go internal/sandbox/pruning/images.go internal/sandbox/pruning/images_test.go
git commit -m "feat(state): retain pending runner-image builds across prune"
```

---

### Task 4: Background Materializer Runner

**Files:**
- Create: `internal/sandbox/image/background.go`
- Create: `internal/sandbox/image/background_test.go`

**Interfaces:**
- Consumes: `ImagePlan`, `BuildImage`, `EnsureLoaded`, `state.WritePendingImage/ReadPendingImage/UpdatePendingImageOwned/ClearPendingImageOwned`, `termio.BackgroundProgress`, `docker.Client`, `msb.ImageStore`.
- Produces:
  - `type BackgroundJob struct { Key state.Key; Plan ImagePlan; Trigger string; AgentVersion string }` (`Trigger` is `"stale"` or `"upgrade"`).
  - `type BackgroundOutcome struct { Built bool; Loaded bool; Info ImageInfo }`
  - `func MaterializeBackground(ctx context.Context, dclient docker.Client, mclient msb.ImageStore, job BackgroundJob, ui termio.Reporter) (BackgroundOutcome, error)`
  - Semantics: write `building` marker (source signature, trigger, agent version, created time) before building; call `BuildImage`; on build error/cancel clear the marker and return `Built=false`; on build success update marker `built` with digest/content ref; call `EnsureLoaded`; on load error/cancel keep the `built` marker (the Docker tag is valid; next start loads lazily) and return `Built=true, Loaded=false` error; on load success update marker `loaded` with the returned `Info.Ref`/digest and return success. The task performs no `HomeState` writes and no VM operations.

- [ ] **Step 1: Write failing materializer tests**

In `image/background_test.go`, use docker/msb mocks and a temp state root:
- `TestMaterializeBackgroundBuildsLoadsAndUpdatesMarker`: build + load succeed; marker transitions `building → built → loaded` (capture via a marker-update seam or read final marker); outcome has `Built=true`, `Loaded=true`, `Info.Ref` content ref; docker build/msb load called once.
- `TestMaterializeBackgroundBuildFailureClearsMarker`: build returns error; outcome `Built=false`; marker absent; no msb load.
- `TestMaterializeBackgroundBuildCancelClearsMarker`: cancelled context during build returns error; marker absent.
- `TestMaterializeBackgroundLoadFailureKeepsBuiltMarker`: build succeeds, `ImageLoad` fails; outcome `Built=true`, `Loaded=false`; marker remains `built` with the built digest/ref; error is non-nil and wrapped for the maintenance warning.
- `TestMaterializeBackgroundLoadCancelRemovesIncompleteRef`: load fails/cancels; `MaterializeBackground` triggers a best-effort `ImageRemove` of the newly created content ref (only the new target ref that did not exist before the load, never an existing candidate/VM ref); marker stays `built`. Leave `EnsureLoaded`'s VM-create behavior unchanged.
- `TestMaterializeBackgroundAlreadyCurrentSkipsBuild`: another builder completed the same source under the lock; `BuildImage` skips build, load still runs/idempotent, marker ends `loaded` and outcome `Built=true`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image -run 'TestMaterializeBackground' -v`
Expected: compile failure for missing types/function.

- [ ] **Step 3: Implement the background materializer**

Create `background.go` with the outcome/marker state machine. Pass `termio.BackgroundProgress(ui)` into `BuildImage` and `EnsureLoaded`. Implement cleanup of a failed/cancelled load by removing only the content ref created by this load when it did not exist before the load (check `ImageGet` before, call `ImageRemove(ctx, targetRef, true)` after failure; ignore removal error in verbose/warn reporter). Wrap errors with enough context for a `maintenance: <name>: ...` warning.

- [ ] **Step 4: Run image tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image/background.go internal/sandbox/image/background_test.go
git commit -m "feat(image): run background materialization with pending marker"
```

---

### Task 5: Prepare Image Disposition, Policy, and Background Wiring

**Files:**
- Create: `internal/sandbox/prepare/image_disposition.go`
- Create: `internal/sandbox/prepare/image_disposition_test.go`
- Modify: `internal/sandbox/viperconfig/config.go`, `validate.go`, `configkeys_test.go`, `validate_test.go`
- Modify: `internal/runoptions/runoptions.go`, `runoptions_test.go`
- Modify: `internal/sandbox/options/options.go`
- Modify: `internal/sandbox/prepare/prepare.go`
- Modify: `internal/sandbox/prepare/preview.go` (only if shared plan helper changes)
- Modify: `internal/sandbox/lifecycle/lifecycle.go`, `lifecycle_test.go`
- Modify: `internal/sandbox/prepare/prepare_sandbox_flow_test.go`, `prepare_test.go`
- Modify: `cmd/agents-sandbox/commands_cli.go`, `cmd/agents-sandbox/cli_run_shell_test.go`
- Modify: `docs/configuration/launcher.md`, `docs/runner-image.md`, `.operator-shared/specs/vm/lifecycle.md`, `.operator-shared/specs/runner-image/image-build.md`

**Interfaces:**
- Consumes: Task 1 `PlanImage`/`BuildImage`, Task 2 `RegisterOutliving`/`Drain(ctx)`, Task 3 pending marker, Task 4 `MaterializeBackground`/`BackgroundJob`, existing `prepare.resolveVersionStage`, `ensureHomeStage`, `planReconfigStage`, `ensureVMStage`, `resolveReconfigDecision`, `detectAndOfferMemoryRaise`, `detectAndOfferDiskRaise`, `volume`/`reconfig` helpers.
- Produces:
  - `viperconfig.KeyImageRebuild = "image.rebuild"`, `type ImageConfig struct { Rebuild string mapstructure:"rebuild" }`, `Config.Image ImageConfig mapstructure:"image"`; validation values `now`, `background`, `ask`; env derived `AGENTS_SANDBOX_IMAGE_REBUILD`; golden config-bind/env tests updated.
  - `options.RunOptions.ImageRebuild string` (empty means `ask` for eligibility logic); `options.RunOptions.RegisterMaintenance func(name string, run func(context.Context, termio.Reporter) error)`.
  - `prepare/image_disposition.go`: `type imageDisposition int` (`now`, `background`, `keep`), `type imageDecision struct { Plan image.ImagePlan; RunInfo image.ImageInfo; Materialized bool; Disposition imageDisposition; backgroundUpgradeRegistered bool }`, `resolveImageDisposition(...) (imageDisposition, bool, error)` (the bool is the rememberable-dialog flag settled by the caller), `promptImageDisposition(ui termio.UI, reasons []string) (imageDisposition, bool, error)`, `rememberImageRebuildAnswer(paths, opts, k, answer)` using `resourceproposal.PersistSetting` and the same project-config/env-override refusal rules as `rememberHomeVolumeAnswer`.
  - `prepare.registerBackgroundBuild(opts options.RunOptions, dclient docker.Client, mclient msb.ImageStore, job image.BackgroundJob, onBuildFailure func(context.Context)) bool` registers an outliving task named `"image rebuild"` via `opts.RegisterMaintenance`; returns false when no registrar/background service is available (callers fall back to `now`).
  - Lifecycle stage IDs: add `PlanImage` and `ResolveImageDisposition`; keep `EnsureImage` as the materialize step. `PrepareSandbox` runs resolve-version → plan-image → ensure-home → prepare/assess reconfig → resolve-image-disposition → ensure-image (when `now`) → plan-reconfig → ensure-vm → setup; update `lifecycle.Order()` and the lifecycle spec table/tests. The pre-dialog eligibility check uses the final desired config after memory/disk raise offers and requires a running project VM, an existing current image, and a reconfig plan on the current image with `Recreate == false`; `background`/`ask` only offer when eligible, and `background` falls back to `now` if the final check becomes ineligible before registration.

- [ ] **Step 1: Write failing config, disposition, and flow tests**

`viperconfig`:
- `TestValidateImageRebuild`: accepts `now|background|ask`, rejects others with the key name; unset is allowed; add `KeyImageRebuild` to the golden bind/env key lists.

`runoptions`:
- `TestBuildCarriesImageRebuildFromConfig` and env override test.

`prepare/image_disposition_test.go` (unit seam tests):
- `TestResolveImageDispositionNonInteractiveAlwaysNow`: `with current image`, running eligible VM, `ask` with non-interactive UI selects no prompt and returns `now`.
- `TestResolveImageDispositionIneligibleAlwaysNow`: no current image, no running VM, live VM requires recreate (e.g., env/mount change), explicit `--rebuild`, explicit differing `--agent-version`, and `--no-rebuild` (where applicable) return `now`/no prompt.
- `TestResolveImageDispositionPolicyNowBackgroundAsk`: `image.rebuild=now` → `now` no prompt; `background` → `background`; `ask` prompts once with the three choices, maps choice 1/2/3 to `now`/`background`/`keep`; skip choice offers no remember; choices 1/2 offer remember and write only to the user config layer (project-config/env refusal tested like `home_volume_answer_test.go`).
- `TestEligibilityFallsBackToNowWhenRaiseRequiresRecreate`: a live VM kept before a memory/disk raise, then accepting a raise that makes the final plan recreate → disposition becomes `now` and no background task is registered.
- `TestDialogueNamesBuildReasons`: prompt text lists `plan.Reasons`.

`prepare_sandbox_flow_test.go`:
- `TestPrepareSandboxPlanReconnectUsesCurrentImageWithoutBuilding`: running VM + matching state + stale plan + `image.rebuild=background`; docker build count zero, VM connect called, current `ImageInfo`/agent version recorded, outliving task registered and not started until `StartMaintenance`.
- `TestPrepareSandboxBackgroundTaskAdoptsOnNextStart`: use `image`/msb/docker mocks and temp state; first prepare registers task; run task to completion (via registered runner); pending marker `loaded`; second prepare sees new image, no build/load, recreates VM, runs home-volume policy, clears marker after VM create, records new agent version.
- `TestPrepareSandboxKeepSkipsBuildAndDoesNotRegisterTask`: reconnect current image, no marker/task; next run asks again (or remembers `now`).
- `TestPrepareSandboxNowStillBuildsBeforeVM`: default/now path unchanged; build happens before ensure-vm; trace contains plan-image/resolve-image-disposition/ensure-image/plan-reconfig/ensure-vm.
- `TestPrepareSandboxBackgroundTaskWaitsAfterSessionAndCancels`: wire a fake group/runner through cmd harness or session seam; ensure task runs after prepare returns, continues after attach, notice/cancel behavior from Task 2; cancellation leaves old tag and session exit status unchanged.
- `TestPrepareSandboxEligibilityRechecksVMUnderLock`: VM disappears/replaced between plan and ensure-vm; normal rerun/error path, no silent VM create on stale plan.
- `TestPreviewRemainsReadOnlyWithImageRebuildSet`: `PreviewSandbox` with `image.rebuild=background` performs no build, prompt, marker write, or task registration and still reports the same build decision.

`cmd` tests:
- `TestRunAndShellCarryRegisterMaintenance`: verifies cmd wires `opts.RegisterMaintenance = group.RegisterOutliving` and upgrades `StartMaintenance`, and lifecycle trace in all modes (update existing trace test expectations).

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/viperconfig ./internal/runoptions ./internal/sandbox/prepare ./cmd/agents-sandbox -run 'TestValidateImageRebuild|TestBuildCarriesImageRebuild|TestResolveImageDisposition|TestPrepareSandboxPlanReconnect|TestPrepareSandboxBackground|TestPrepareSandboxKeep|TestPrepareSandboxNowStill|TestPrepareSandboxEligibility|TestRunAndShellCarryRegisterMaintenance' -v`
Expected: compile failure for the new config/options/disposition/stage APIs.

- [ ] **Step 3: Implement config, disposition, and prepare wiring**

Add the config block/key/validation/env binding and `RunOptions.ImageRebuild`/`RegisterMaintenance`. Implement the disposition resolver and prompt/remember helper; reuse `home_volume_answer.go`'s ownership/override refusal. Restructure `PrepareSandbox`:
- `plan-image` calls `image.PlanImage`; when `plan.HasCurrent` is false, materializes target immediately (mandatory) and returns target info; when present, returns current image info plus plan.
- `ensure-home` receives the run image (current when deferral is possible, target when mandatory) and records that image's agent version/offered mark; split/prepare the reconfig facts (config files, live VM, raise offers) so eligibility is checked once against the final desired config and reused by the final decision; do not apply a home action before the final run image is chosen.
- `resolve-image-disposition` computes eligibility; for eligible stale current image consult `opts.ImageRebuild`/prompt; on `now` call `image.BuildImage` and update the run image/agent-version record; on `background` keep current image info and register `MaterializeBackground` via `registerBackgroundBuild`; on `keep` do neither. Register only after the final eligibility/raise result; if no registrar exists, fall back to `now`.
- `plan-reconfig`/`ensure-vm` continue with the final run image; next-start adoption follows the existing digest-change recreate/home-volume path; clear the pending marker when a VM is actually created/recreated with the target digest (or when a plan sees the target superseded and clears stale markers).
- Update `lifecycle` constants/order/tests and docs/specs named above; do not change `build`, volume, `image inspect`, or `--dry-run-vm` eager paths (`ensureImageHook` and existing stage seams stay for other callers/tests).

- [ ] **Step 4: Run prepare, cmd, config, and lifecycle tests**

Run: `go test -tags microsandbox_ffi_path ./internal/viperconfig ./internal/runoptions ./internal/sandbox/prepare ./internal/sandbox/lifecycle ./cmd/agents-sandbox`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/viperconfig internal/runoptions internal/sandbox/options/options.go internal/sandbox/prepare internal/sandbox/lifecycle cmd/agents-sandbox docs .operator-shared/specs/vm/lifecycle.md .operator-shared/specs/runner-image/image-build.md
git commit -m "feat(prepare): defer stale runner-image rebuilds with background adoption"
```

---

### Task 6: Agent Upgrade Prompt Background Choice and Offered-Claim Release

**Files:**
- Modify: `internal/sandbox/prepare/upgrade.go`
- Modify: `internal/sandbox/prepare/upgrade_test.go`
- Modify: `internal/sandbox/prepare/prepare.go` (version stage/disposition handoff)
- Modify: `internal/sandbox/state/state.go` (add `RemoveOfferedVersion` helper, or new `offered.go`)
- Create: `internal/sandbox/state/offered_test.go` (or extend `state_test.go`)
- Modify: `internal/sandbox/prepare/prepare_sandbox_flow_test.go`
- Modify: `docs/configuration/launcher.md`, `docs/runner-image.md`, `.operator-shared/specs/state/upgrade-state.md`, `.operator-shared/specs/configuration/dialog-answers.md`

**Interfaces:**
- Consumes: Task 5 `imageDisposition`/`background` registration/eligibility, Task 4 `BackgroundJob` `Trigger:"upgrade"`/`AgentVersion`, Task 3 marker fields.
- Produces:
  - `type upgradeChoice int` (`upgradeNow`, `upgradeBackground`, `upgradeKeep`, `upgradeQuit`), `func promptUpgrade(ui termio.UI, a agent.Agent, current, latest string, allowBackground bool) (upgradeChoice, error)`. Background choice is appended only when `allowBackground`; non-interactive still logs and returns `upgradeKeep`.
  - `func releaseOfferedVersion(k state.Key, version string, ui termio.Logger)` using `state.WithHomeState` to remove `version` from `hs.OfferedVersions` while preserving all other fields; `state.RemoveOfferedVersion(k Key, version string) error`.
  - `resolveBuildVersion` returns the selected target version, whether an upgrade was accepted, whether it was a background upgrade, and the offered version (either a named `buildVersionResult` struct or the existing tuple extended; pick one and update all tests consistently). When the user chooses background, the current run's build version stays the current image version and the target latest version is passed as the background job's `AgentVersion`; no synchronous build is triggered.
  - `registerBackgroundBuild`'s `onBuildFailure` callback releases the offered claim when the background outcome has `Built == false` (build failed/cancelled). A stale `building` marker with `Trigger == "upgrade"` and `AgentVersion` set is also converted to a released offered claim on the next prepare before resolving the upgrade prompt (then cleared/superseded as appropriate).

- [ ] **Step 1: Write failing upgrade prompt and claim tests**

In `prepare/upgrade_test.go`:
- `TestPromptUpgradeOffersBackgroundOnlyWhenAllowed`: with `allowBackground=true`, choices contain `r` (now), `b` (background), `k` (keep), `q` (quit) and each maps to the matching `upgradeChoice`; with false, no background choice; non-interactive logs the availability and returns `upgradeKeep` without prompting; default selection remains `r`.
- `TestResolveBuildVersionBackgroundReturnsCurrentForRun`: current image label `1.0.0`, latest `2.0.0`, eligible running VM, user selects background; returns current version as run version, background target `2.0.0`, `shallUpgrade=false`/`backgroundUpgrade=true`, offered version recorded.
- `TestBackgroundUpgradeFailureReleasesOfferedClaim`: after claiming `2.0.0`, invoke the registered background task with a failing build; `HomeState.OfferedVersions` no longer contains `2.0.0`; other fields/fingerprints preserved; a second `resolveBuildVersion` offers `2.0.0` again.
- `TestStaleBackgroundUpgradeMarkerReleasesClaimOnNextStart`: seed a `building` pending marker with trigger `upgrade`/agent version `2.0.0` and `OfferedVersions: ["2.0.0"]`; next prepare releases the claim before resolving and prompts/offers again.
- `TestBackgroundUpgradeSuccessKeepsClaimAndAdopts`: successful background build keeps the offered claim; next start sees the new image label, adopts via recreate, does not re-prompt or rebuild.

In `state/offered_test.go` (or `state_test.go`):
- `TestRemoveOfferedVersionPreservesOtherFields`: removes only the named version; missing version/state are no-ops; fingerprints and other fields unchanged.

In `prepare_sandbox_flow_test.go`:
- `TestPrepareSandboxUpgradeBackgroundChoice`: interactive UI selects background from the upgrade prompt; no synchronous build; background task registered; current session uses current image; next start adopts new version.
- `TestPrepareSandboxUpgradeBackgroundIneligibleFallsBack`: no running VM/eligible path omits background or resolves to now; `--no-rebuild` keeps existing behavior.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare ./internal/sandbox/state -run 'TestPromptUpgrade|TestResolveBuildVersionBackground|TestBackgroundUpgrade|TestStaleBackgroundUpgrade|TestRemoveOfferedVersion|TestPrepareSandboxUpgradeBackground' -v`
Expected: compile failure for `upgradeChoice`/new return shape/`RemoveOfferedVersion`.

- [ ] **Step 3: Implement the upgrade background path**

Add `RemoveOfferedVersion` to state (locked transaction). Change `promptUpgrade` to return `upgradeChoice` and add the background choice conditionally. Thread the background target through `resolveVersionStage`/`versionDecision` into the disposition stage: background upgrade sets `imageDispositionBackground` with the target agent version only when eligibility holds; otherwise it behaves as today (`now`/keep). Wire the background job's `Trigger`/`AgentVersion` and failure callback to release the offered claim; on next start, process a stale `building` upgrade marker before prompt resolution so a crashed process cannot strand the release. Update existing upgrade tests for the new signature and update docs (`image.rebuild`, upgrade prompt choices, background build semantics) plus spec clauses in `specs/state/upgrade-state.md` and `specs/configuration/dialog-answers.md`.

- [ ] **Step 4: Run the focused and full affected tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare ./internal/sandbox/state ./cmd/agents-sandbox`
Expected: PASS.

- [ ] **Step 5: Run the repo gates for changed areas**

Run: `make check-local-changes` (and `make brain-check` if `.operator-shared` was edited)
Expected: PASS. Run `make lint` after the last major edit; fix formatting with `make fmt` rather than manual edits. Add a `changelog.d/<PR-number>.feature.md` fragment once the PR number is known (or note it in the PR task).

- [ ] **Step 6: Commit**

```bash
git add internal/sandbox/prepare internal/sandbox/state docs .operator-shared
git commit -m "feat(upgrade): offer background rebuild and release failed offers"
```
