# Unified Image Rebuild Decision Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the separate stale-image disposition and agent-upgrade prompt with one rebuild-decision dialog and one cause model, remove the background-upgrade offered-version claim lifecycle, and make background rebuilds eligible for non-running project VMs.

**Architecture:** `resolve-version` resolves the current agent version and returns an `agentUpgrade` candidate without prompting or writing `offered_versions`; `resolve-image-disposition` combines stale `ImagePlan.Reasons` and the upgrade cause into one cause list, one eligibility check, one dialog, and one target plan. A rebuild-now or background action targets the upgrade version when an upgrade cause exists; a skip keeps the current image/version. Background is eligible whenever a current image exists and the per-key job lock is free, including stopped/absent VMs, and reconfig recreate/restart applies on the current image this run.

**Tech Stack:** Go 1.27, Cobra CLI, Docker/msb image planning and background materialization, `termio` dialogs, ONEYAML state sidecar.

**Spec:** `.operator-shared/plans/2026-12-21-unified-image-rebuild-decision.md`

## Global Constraints

- Keep the stage order: `resolve-identity` → `resolve-version` → `plan-image` → `ensure-home` → `resolve-image-disposition` → `ensure-image` → `plan-reconfig` → `ensure-vm` → `setup-sandbox`.
- `--dry-run` stays read-only (no network check, prompt, or write); `--dry-run-vm`/`skipVM` never registers background work or writes markers.
- `--no-rebuild` keeps its reuse-with-warning path; `--rebuild` forces a rebuild now and never offers background or lets the forced stale rebuild be skipped.
- `offered_versions` is written only on an explicit "don't offer this upgrade again" choice; never on prompt display, acceptance, build success/failure, marker clear, or recovery.
- No `HomeState` schema change; `pending-image.yaml` remains a transient sidecar.
- Preserve background output replay after attach, Ctrl-C cancellation without changing session exit status, fresh-home prefill from the image actually started this run, and pruning protection for pending/building images.
- Follow existing `AGENTS.md` conventions: self-documenting names, concise contract comments, `make fmt`/`make lint` not manual formatting, TDD per task, one test file per unit.

## Review Focus

- Background choice while a live background job holds the per-key lock: user must not be promised a second job; background option must be omitted (test in Task 4).
- Running VM with reconfig requiring recreate/raise + background choice: reconfig must apply now on the current image, not be deferred (Task 4).
- `--rebuild` with an available upgrade: declining the upgrade must still rebuild the current version now and record the explicit don't-offer choice (Tasks 2 and 7).
- `offered_versions` read failure vs missing state before prompting: missing state offers; read failure warns and suppresses; no partial state created before home resolution (Task 2).
- Deferred background recheck inspection failure / reused cache ref: must fail closed and protect the reused ref from prune (Tasks 5 and 6).

---

### Task 1: Integrate current main

**Files:**
- Modify (conflict resolution): `cmd/agents-sandbox/commands_cli.go`, `internal/sandbox/prepare/prepare.go`, `internal/sandbox/prepare/prepare_test.go`

**Interfaces:** none.

- [ ] **Step 1: Fetch and merge main**

Run: `git fetch origin main && git merge origin/main`
Expected: conflicts only in the three files named when the branch was created; resolve them preserving main's setup reservation / pending-review retirement changes and this branch's stage/version changes.

- [ ] **Step 2: Verify targeted packages compile and pass**

Run: `go test ./cmd/agents-sandbox ./internal/sandbox/prepare`
Expected: PASS (or run `make fmt` first if formatting conflicts).

- [ ] **Step 3: Commit the merge**

```bash
git add cmd/agents-sandbox/commands_cli.go internal/sandbox/prepare/prepare.go internal/sandbox/prepare/prepare_test.go
git commit -m "merge main into feat/1278-unified-image-decision"
```

---

### Task 2: Unified rebuild decision and dialog in prepare

**Files:**
- Modify: `internal/sandbox/prepare/upgrade.go`, `internal/sandbox/prepare/prepare.go`, `internal/sandbox/prepare/image_disposition.go`
- Test: `internal/sandbox/prepare/upgrade_test.go`, `internal/sandbox/prepare/image_disposition_test.go`, `internal/sandbox/prepare/prepare_test.go`, `internal/sandbox/prepare/prepare_sandbox_flow_test.go`

**Interfaces:**
- Consumes: existing `checkAgentUpgrade`, `recoverAgentVersion`, `planRunnerImage`, `image.BuildImage`, `image.MaterializeBackground`, `persistOfferedVersion`, `offerRememberImageRebuild`, `reportConfiguredImageRebuild`.
- Produces:
  - `type agentUpgrade struct { current string; target string }`
  - `type versionDecision struct { buildVersion string; userProvided bool; upgrade *agentUpgrade }`
  - `func availableAgentUpgrade(ctx context.Context, a agent.Resolved, k state.Key, current string, latestVersion func(context.Context, agent.Agent) (string, error), ui termio.Logger) *agentUpgrade`
  - `type imageDispositionRequest struct { Plan image.ImagePlan; Upgrade *agentUpgrade; AgentName string; Opts options.RunOptions; Key state.Key; UI termio.UI; Eligible bool }`
  - `type imageDispositionDecision struct { disposition imageDisposition; remember bool; markOffered string; prompted bool }`
  - `func resolveImageDisposition(req imageDispositionRequest) (imageDispositionDecision, error)`
  - `type rebuildPromptOptions struct { reasons []string; upgrade *agentUpgrade; agentName string; allowBackground bool; allowSkip bool }`
  - `type rebuildPromptAnswer struct { disposition imageDisposition; markOffered bool }`
  - `func promptImageRebuild(ui termio.UI, opts rebuildPromptOptions) (rebuildPromptAnswer, error)`
  - `imageDecision` gains `OfferedVersion string`; remove `acceptedUpgrade`, `upgradeClaim`, `upgradeChoice`, `promptUpgrade`, `upgradeBackgroundAvailable`, `resolveBackgroundUpgradeDisposition`, `buildVersionResult`, `pendingUpgrade`, `releaseOfferedVersion`, `errUpgradeQuit`.
  - `func registerBackgroundBuild(opts options.RunOptions, dclient docker.Client, mclient msb.ImageStore, job image.BackgroundJob) bool` (no failure callback).

- [ ] **Step 1: Write failing upgrade-candidate tests**

In `upgrade_test.go`, replace prompt/claim tests with tests asserting:
- `TestAvailableAgentUpgradeReturnsCandidateWithoutOffering`: checker returns newer `Y`; result `{current:"X",target:"Y"}`, `HomeState` unchanged (no offered mark, no fingerprint change).
- `TestAvailableAgentUpgradeSkipsOfferedVersion`: `offered_versions` already contains `Y`; returns nil.
- `TestAvailableAgentUpgradeOffersWhenStateMissing`: no state file; returns candidate without creating state.
- `TestAvailableAgentUpgradeWarnsAndSuppressesOnProjectStateReadError`: read failure logs warning and returns nil.
- `TestResolveBuildVersionDoesNotPromptOrWriteOffered`: interactive UI has no `SelectCalls`; returns `upgrade` candidate and offered set unchanged.
- `TestResolveBuildVersionNoCurrentImageInteractiveVersionChoice`: absent image + candidate + interactive Select `"2"` (keep current/don't offer) returns `buildVersion == "X"`, `upgrade == nil`, and writes `Y` to `offered_versions`; Select `"1"` returns `buildVersion == "Y"`, `upgrade == nil`, no offered mark.

Run: `go test ./internal/sandbox/prepare -run 'TestAvailableAgentUpgrade|TestResolveBuildVersion' -count=1`
Expected: FAIL to compile/assert because the candidate API and non-prompting resolution do not exist yet.

- [ ] **Step 2: Write failing disposition/dialog tests**

In `image_disposition_test.go`, replace old prompt tests with:
- `TestResolveImageDispositionUnifiesStaleAndUpgradeCauses`: stale plan (`NeedsBuild=true,HasCurrent=true,VMS running`) + upgrade cause; interactive UI records exactly one `Select` with prompt text containing a stale reason and `agent X → Y` wording; choice `"1"` returns `disposition now`.
- `TestImageRebuildDialogChoices`: table asserting keys/answers: now, background (only when `allowBackground`), skip, skip-and-dont-offer (only when upgrade cause and `allowSkip`); when `allowSkip=false` (forced `--rebuild`) with upgrade cause, answers are rebuild-with-target now vs rebuild-current-now-and-mark-offered.
- `TestResolveImageDispositionUpgradeCausePromptsDespitePolicy`: with `Opts.ImageRebuild` unset/`now`/`background` and an upgrade cause, active interactive UI is prompted once; stale-only with those policies does not prompt (existing table stays green).
- `TestResolveImageDispositionSkipIsPerRunAndDontOfferMarksVersion`: plain skip returns `disposition keep`, `markOffered ""`; don't-offer returns `disposition keep`, `markOffered "Y"`.
- `TestResolveImageDispositionNonInteractiveUpgradeKeepsCurrentAndLogsInfo`: non-interactive `upgrade != nil` logs `"<agent> <latest> available (image has <current>)"`, never selects, no mark; stale cause still follows policy.

Run: `go test ./internal/sandbox/prepare -run 'TestResolveImageDisposition|TestImageRebuildDialog' -count=1`
Expected: FAIL because old API prompts only stale and returns `(imageDisposition, bool, error)`.

- [ ] **Step 3: Implement candidate resolution in `upgrade.go`**

- Change `resolveBuildVersion` to return `(versionDecision, error)` with `buildVersion`, `userProvided`, `upgrade`; keep precedence (`ResolveAgentVersionForBuild`, pin, no checker, recover baseline, empty baseline, `--no-rebuild`) and `reconcileStaleBackgroundImageMarker` unchanged for now.
- Implement `availableAgentUpgrade` using `checkAgentUpgrade`, `a.Upgrade.NewerThan`, and a read-only `state.WithHomeState` read of `hs.Offered(latest)` that returns `false` without writing; warn and suppress on read error; offer when state is missing.
- For an absent current image with an upgrade candidate: non-interactive logs the info line and keeps current; interactive calls `promptImageRebuild` with `allowBackground:false, allowSkip:false, upgrade:&agentUpgrade{...}`, builds the chosen target (`Y` or current `X`), and writes `offered_versions` only when the answer has `markOffered`.
- Delete `acceptedUpgrade`, `upgradeClaim`, `upgradeChoice`, `promptUpgrade`, `pendingUpgrade`, `releaseOfferedVersion`, `upgradeBackgroundAvailable`, `buildVersionResult`, `buildVersionResultFor`, `errUpgradeQuit`.

- [ ] **Step 4: Implement unified disposition and dialog in `image_disposition.go`**

- Implement `promptImageRebuild` with the choices from the spec: `Rebuild now`, `Rebuild in background` (when `allowBackground`), `Skip this rebuild` (when `allowSkip`), `Skip and don't offer <target> again` (upgrade + `allowSkip`); forced-rebuild (`allowSkip=false`) upgrade case offers rebuild-with-target vs rebuild-current-and-dont-offer. Return `rebuildPromptAnswer`; propagate select errors.
- Implement `resolveImageDisposition`:
  - no stale and no upgrade cause → `now` no prompt;
  - explicit `--rebuild` + no upgrade → `now`; explicit `--rebuild` + upgrade → forced prompt with `allowBackground:false, allowSkip:false`;
  - explicit pin change (`explicitAgentVersionChanged`) → `now` no prompt;
  - stale-only → keep existing `now`/`background` (eligible) / `ask` (interactive prompt; non-interactive/ineligible now) behavior and remember semantics;
  - upgrade cause interactive → always one prompt (combining stale reasons), with background only when `Eligible`; non-interactive logs info, keeps current version, then applies stale-only policy to a simultaneous stale cause;
  - `remember` true only for a configured `ask` answer of now/background; `markOffered` set only for skip-and-dont-offer.
- Implement `registerBackgroundBuild` 4-arg signature.

- [ ] **Step 5: Wire the stage pipeline in `prepare.go`**

- Update `resolveVersionStage` to return the new `versionDecision`; remove accepted upgrade fields.
- Update `planImageStage` to use `version.buildVersion`/`version.userProvided` only; remove accepted-background replan/build paths.
- Update `resolveImageDispositionStage`: compute `staleReasons`; log non-interactive upgrade info; if `version.upgrade != nil`, plan target via `planRunnerImage(..., version.upgrade.target, version.userProvided, ui)` (wrap errors as `ensuring image failed`), choose target plan for now/background; call `resolveImageDisposition`; set `decision.Plan` to target plan when action now/background with upgrade cause, `decision.RunInfo` to target current info if target already current, `decision.OfferedVersion` from `markOffered`; register background job with target plan; apply existing fallback to now when registrar unavailable; call `reportConfiguredImageRebuild`/`offerRememberImageRebuild` only under their existing conditions (skip configured line when an upgrade prompt drove the choice).
- Remove claim release/commit calls: `version.releaseAcceptedUpgrade`, `commitAcceptedUpgrade`, `finishNoBuildImageDecision` accepted branch, `buildPlannedImage` claim handling; remove `forceNow` accepter logic.
- Move offered mark persistence out of `ensureHomeForRun`/`ensureHomeStage` (drop `offeredVersion` parameters) and persist `decision.OfferedVersion` once in/after `commitPendingFreshHome` for both existing and pending fresh homes.

- [ ] **Step 6: Update flow tests**

Rewrite `prepare_sandbox_flow_test.go` tests for removed claim/prompt behavior: `TestPrepareSandboxUpgradeRebuildsImage`, `TestPrepareSandboxRecordsTheOfferedUpgradeOnAFreshProject`, `TestPrepareSandboxFailedUpgradeBuildOnFreshStateReleasesClaim`, `TestPrepareSandboxUpgradeBackground*`, `TestBackgroundUpgrade*`, `TestPrepareSandboxSyncUpgrade*` → assert one dialog at disposition, target selection, offered mark only on don't-offer-again, failed build re-offers next run (no offered mark), and no released-claim paths. Keep stale-only behavior tests green with new signatures.

Run: `go test ./internal/sandbox/prepare -count=1`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/sandbox/prepare/
git commit -m "refactor(prepare): unify rebuild decision and drop upgrade claims"
```

---

### Task 3: Remove offered-claim lifecycle from state, background jobs, and pruning

**Files:**
- Modify: `internal/sandbox/state/pending_image.go`, `internal/sandbox/image/background.go`, `internal/sandbox/pruning/liveness.go`, `internal/sandbox/prepare/upgrade.go`, `internal/sandbox/prepare/image_disposition.go`
- Test: `internal/sandbox/state/pending_image_test.go`, `internal/sandbox/image/background_test.go`, `internal/sandbox/pruning/liveness_test.go`, `internal/sandbox/prepare/image_disposition_test.go`, `internal/sandbox/prepare/prepare_sandbox_flow_test.go`

**Interfaces:**
- Removes `state.ClearPendingImageReleasingOffered`, `releasePendingImageOfferedLocked`, `state.PendingImage.Trigger`, `PendingImageTriggerStale`, `PendingImageTriggerUpgrade`, `image.BackgroundJob.Trigger`, `retireAbandonedUpgradeMarker`, `backgroundTriggerStale`, `backgroundTriggerUpgrade`.
- Keeps `PendingImage.AgentVersion` (upgrade target identity), statuses `building`/`built`/`loaded`, locks, and `ClearPendingImage`/`UpdatePendingImage`/`ClearExpiredPendingImage`.

- [ ] **Step 1: Write failing tests**

- `state/pending_image_test.go`: replace `TestClearPendingImageReleasingOffered*` with `TestClearPendingImageAndClearExpiredLeaveOfferedVersionsUntouched`: seed a building marker with `AgentVersion` and an `offered_versions` entry; `ClearPendingImage(k)` and `ClearExpiredPendingImage(k, ...)` clear the marker and leave `HomeState.Offered(...)` true.
- `image/background_test.go`: replace `TestMaterializeBackgroundRetiresAbandonedUpgradeMarkerClaim` with `TestMaterializeBackgroundOverwritesDeadBuildingMarkerWithoutTouchingOffered`: a dead `building` upgrade marker with an offered version is overwritten by the new job's marker; `offered_versions` stays intact; no `Trigger` field.
- `pruning/liveness_test.go`: replace `TestClearExpiredPendingImageRetiresUpgradeClaim` / `...KeepsLiveJobMarkerAndClaim` with assertions that expired clearing leaves `offered_versions` untouched and a live job's marker is preserved.
- `prepare/image_disposition_test.go`: update `pendingImageSuperseded` tests so a building upgrade marker with a changed source clears like any other marker when no job is live.
- `prepare/prepare_sandbox_flow_test.go`: replace `TestPrepareSandboxDead...` / claim-release assertions with `TestPrepareSandboxClearsDeadBuildingMarkerWithoutTouchingOfferedVersions`.

Run: `go test ./internal/sandbox/state ./internal/sandbox/image ./internal/sandbox/pruning ./internal/sandbox/prepare -run 'LeaveOffered|WithoutTouchingOffered|OverwritesDeadBuilding' -count=1`
Expected: FAIL (trigger-specific claim release still present / new tests assert absent field/behavior).

- [ ] **Step 2: Remove claim release from state**

- Drop `Trigger` from `PendingImage` and its constants; drop `releasePendingImageOfferedLocked` and `ClearPendingImageReleasingOffered`; make `ClearExpiredPendingImage` clear expired markers under the existing locks with no HomeState access.
- Update `pendingImage.go` comments to state markers are prune/adoption state only.

- [ ] **Step 3: Simplify background materialization and pruning**

- `image.BackgroundJob` drops `Trigger`; `MaterializeBackground` writes its `building` marker directly after acquiring the job lock (replacing any dead building marker; `WritePendingImage` validates the existing schema), and removes `retireAbandonedUpgradeMarker`.
- `pruning/liveness.go` `ClearExpiredPendingImages` and comments drop the upgrade-claim explanation; no offered-version access.

- [ ] **Step 4: Simplify prepare marker reconciliation/superseding**

- `reconcileStaleBackgroundImageMarker` in `upgrade.go`: with job lock held, clear any `building` marker via `state.ClearPendingImage`; never touch offered versions; keep `skipVM` guard and warnings.
- `image_disposition.go`: remove trigger constants/exception in `pendingImageSuperseded`; a changed non-empty source signature is superseded even for a building marker (job-lock protection still guards live jobs).
- Update all call sites/tests to remove `Trigger`/`ClearPendingImageReleasingOffered` references.

Run: `go test ./internal/sandbox/state ./internal/sandbox/image ./internal/sandbox/pruning ./internal/sandbox/prepare -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/state internal/sandbox/image internal/sandbox/pruning internal/sandbox/prepare
git commit -m "refactor(state,image,pruning): remove background upgrade claim lifecycle"
```

---

### Task 4: Widen background eligibility to non-running VMs and apply reconfig on the current image

**Files:**
- Modify: `internal/sandbox/prepare/prepare.go` (`imageDeferralEligible` → `backgroundRebuildEligible`), `internal/sandbox/prepare/image_disposition.go`
- Test: `internal/sandbox/prepare/prepare_sandbox_flow_test.go`, `internal/sandbox/prepare/image_disposition_test.go`, `internal/sandbox/prepare/prepare_test.go`

**Interfaces:**
- Produces `func backgroundRebuildEligible(key state.Key, opts options.RunOptions, dclient docker.Client, home preparedHome, decision imageDecision, skipVM bool, ui termio.Logger) bool`:
  - false when `skipVM`, `decision.Materialized`, no current image (`decision.RunInfo` zero and no `Plan.HasCurrent`), no registrar (`opts.RegisterMaintenance == nil`), `dclient == nil` or `home.client == nil`, or `--rebuild`;
  - probes the per-key job lock via `tryAcquirePendingImageJobLock(key)`, releases immediately, returns false on contention or lock error (warn on error);
  - ignores VM liveness and reconfig recreate/restart.
- Produces `func pendingImageTargetsUpgrade(key state.Key, target string, ui termio.Logger) bool`: reads the pending marker (warn on read error), returns true when `pending.AgentVersion == target` and status is `built`/`loaded` or status is `building` with the job lock held.
- `resolveImageDispositionStage`: if a pending marker targets `version.upgrade.target`, clear the upgrade cause (verbose log) before prompting; pass `Eligible` from `backgroundRebuildEligible`.

- [ ] **Step 1: Write failing tests**

In `prepare_sandbox_flow_test.go`:
- `TestPrepareSandboxBackgroundEligibleForStoppedVMAndStartsOnCurrentImage`: existing stale image, stopped/no VM, policy `background`; assert VM created/recreated using the current image digest, one background task registered, background builds target; next start adopts (reuse existing adoption fixture style).
- `TestPrepareSandboxBackgroundEligibleWhenRecreateRequiredAppliesReconfigOnCurrentImage`: running VM + accepted memory/disk raise forcing recreate + policy `background` (or dialog choice background); assert VM is recreated on the current image with the raised limit and background task registered (no fallback to now).
- `TestPrepareSandboxBackgroundOmittedWhenJobLockHeld`: hold `state.AcquirePendingImageJobLock`; configured `background` falls back to now with final-outcome info line; interactive upgrade dialog has no background choice.
- `TestPrepareSandboxLivePendingUpgradeSuppressesDuplicateCause`: seed live `building` marker with `AgentVersion` = latest and hold job lock; upgrade check reports latest; assert no upgrade prompt (stale-only/no cause behavior as applicable).
- `TestPrepareSandboxDryRunVMNeverOffersOrRegistersBackground`: `--dry-run-vm` with `image.rebuild=background` and an upgrade cause: no prompt, no registration, no marker/offered write.

Update/replace obsolete tests asserting old running-VM/recreate ineligibility: `TestPrepareSandboxEligibilityFallsBackToNowWhenRaiseRequiresRecreate`, `TestPrepareSandboxEligibilityRechecksVMUnderLock`, `TestPrepareSandboxIneligibleRecreateBuildsNowWithoutPrompt`, `TestPrepareSandboxUpgradeBackgroundIneligibleFallsBack`.

Run: `go test ./internal/sandbox/prepare -run 'TestPrepareSandboxBackground|TestPrepareSandboxLivePending|TestPrepareSandboxDryRunVMNever' -count=1`
Expected: FAIL because eligibility still requires running VM and no recreate.

- [ ] **Step 2: Implement eligibility, probe, and suppression**

- Replace `imageDeferralEligible` with `backgroundRebuildEligible` as specified; remove the `buildReconfigPlan`/live-handle checks. Wire both call sites in `resolveImageDispositionStage`.
- Implement `pendingImageTargetsUpgrade`; call it before computing causes.
- Ensure `plan-reconfig`/`ensure-vm` run unchanged on `decision.RunInfo` (current image) so recreate/restart and reconfig apply now on the current image when disposition is background.

- [ ] **Step 3: Run tests**

Run: `go test ./internal/sandbox/prepare -count=1`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/sandbox/prepare
git commit -m "feat(prepare): allow background rebuilds for non-running VMs and apply reconfig now"
```

---

### Task 5: Fail closed on locked recheck inspection errors

**Files:**
- Modify: `internal/sandbox/image/inspect.go`, `internal/sandbox/image/plan.go`
- Test: `internal/sandbox/image/plan_test.go`, `internal/sandbox/image/background_test.go` (mock not-found errors)

**Interfaces:**
- Produces `func inspectRunnerImageChecked(ctx context.Context, dclient docker.Client, rTag string) (runnerImageState, error)`: returns zero state and nil error only when `docker.IsNotFound(err)` (or config nil as absent); other inspect errors return a wrapped error.
- Produces `func buildDecisionChecked(ctx context.Context, dclient docker.Client, rTag string, buildOpts BuildOptions, dockerfileID string, identity imageIdentity) (bool, []string, runnerImageState, error)`; `buildDecision` keeps existing lenient behavior for `PlanImage`.
- `BuildImage` uses `buildDecisionChecked` for its locked recheck and returns the error (wrapping `"recheck runner image %s: %w"`) before any build/publish; `tagChangedSincePlan` is unchanged.

- [ ] **Step 1: Write failing tests and update not-found mocks**

- Update image test mocks that return `errors.New("No such image")` for genuine tag absence (notably `builtRunnerDockerMock` and `TestBuildImage*` fixtures) to return `cerrdefs.ErrNotFound.WithMessage("no such image")`.
- `TestBuildImageLockedRecheckFailsClosedOnInspectError`: plan builds deferred; initial `PlanImage` inspect succeeds; on `BuildImage` locked recheck, `ImageInspect` returns a transient error (`errors.New("inspect boom")`); assert error returned, no `ImageBuild` call, no tag overwrite.
- `TestBuildImageLockedRecheckNotFoundStillBuilds`: recheck returns `cerrdefs.ErrNotFound`; assert build runs.
- `TestBuildImageEagerPlanFailsClosedOnInspectError`: same transient error on a non-deferred plan; assert error and no build.
- Extend `TestTagChangedSincePlan` table: baseline `Current.DockerfileID == current.DockerfileID` with `ImageID` empty returns false (kills baseline-fallback removal mutant); present tag with empty baseline and no identity (`Present:true`, empty `ImageID`/`DockerfileID`) returns true (kills empty-baseline branch removal).

Run: `go test ./internal/sandbox/image -run 'TestBuildImage.*InspectError|TestBuildImageLockedRecheck|TestTagChangedSincePlan' -count=1`
Expected: FAIL because `BuildImage` treats the transient error as absence and builds.

- [ ] **Step 2: Implement checked inspection and recheck**

- Add `inspectRunnerImageChecked` using `docker.IsNotFound`; implement `buildDecisionChecked` (preserve `Force` short-circuit returning `"forced by --rebuild"` and `NoRebuild` reuse behavior when state is present).
- Switch `BuildImage` to `buildDecisionChecked` and return the error on non-not-found failures.

- [ ] **Step 3: Run tests**

Run: `go test ./internal/sandbox/image -count=1`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/sandbox/image/
git commit -m "fix(image): fail closed on locked recheck inspection errors"
```

---

### Task 6: Protect a reused cache ref and cover job-lock probe branches

**Files:**
- Modify: `internal/sandbox/state/pending_image.go`, `internal/sandbox/pruning/liveness.go`, `internal/sandbox/image/load.go`, `internal/sandbox/image/background.go`
- Test: `internal/sandbox/state/pending_image_test.go`, `internal/sandbox/state/pending_image_lock_test.go`, `internal/sandbox/pruning/liveness_test.go`, `internal/sandbox/image/background_test.go`, `internal/sandbox/image/load_test.go` (or `plan_test.go` if none)

**Interfaces:**
- `state.PendingImage` gains `ReusedRef string \`yaml:"reused_ref,omitempty"\``.
- `image.load.go` produces `func reusableImageRef(ctx context.Context, mclient msb.ImageStore, info ImageInfo) string`, returning the first `imageRefCandidates(info)` entry whose `ImageGet` succeeds and content matches; `ensureLoadedLocked` uses it for the reuse decision.
- `image/background.go` produces `func recordReusableBackgroundRef(ctx context.Context, mclient msb.ImageStore, key state.Key, info ImageInfo, ui termio.Logger)` calling `state.UpdatePendingImage(key, ...)` to set `pending.ReusedRef = reusableImageRef(...)` before `ensureLoadedLocked` (called under the image build lock in `loadBackgroundImage`, which takes `key`).
- `pruning.PruneState.keepsPendingImage` retains a ref when a live `built`/`loaded` marker has `pending.Ref == ref || pending.ReusedRef == ref`.

- [ ] **Step 1: Write failing tests**

- `TestMaterializeBackgroundRecordsReusedRefBeforeLoad`: msb mock has a matching cached name/legacy ref and no content ref; run `MaterializeBackground`; assert no `ImageLoad` call, marker `ReusedRef` equals the reused ref, `loaded` marker's `Ref` equals the reused ref, and `Ref`/`Digest` remain set.
- `TestPendingImageRoundTripsBuildingBuiltLoaded`: include `ReusedRef` in round-trip and update so `UpdatePendingImage` preserves it when advancing to `loaded`.
- `pruning/liveness_test.go::TestKeepsPendingImageTable`: add row for live built/loaded marker with `ReusedRef` matching an aged ref → kept; expired/mismatched → not kept.
- `state/pending_image_lock_test.go::TestProbePendingImageJobLockBranches`: table over missing lock file (false, no file created), held contention (true), flock error (false), open error (false) using the lock seams; annotate any equivalent mode-argument mutant in `probePendingImageJobLock` with a `gomutants:disable-next-line` reason if it cannot change behavior.

Run: `go test ./internal/sandbox/image ./internal/sandbox/state ./internal/sandbox/pruning -run 'Reused|ProbePendingImageJobLock|KeepsPendingImage' -count=1`
Expected: FAIL because `ReusedRef` and probe coverage are absent.

- [ ] **Step 2: Implement ref recording and retention**

- Add `ReusedRef` field; update pruning retention; extract `reusableImageRef` and use it in `ensureLoadedLocked`.
- In `loadBackgroundImage`, pass `key` and call `recordReusableBackgroundRef` before `ensureLoadedLocked` so the marker update runs under the pending-image coordination lock (excluding prune) and records the reused candidate before the load.

- [ ] **Step 3: Run tests**

Run: `go test ./internal/sandbox/image ./internal/sandbox/state ./internal/sandbox/pruning -count=1`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/sandbox/state internal/sandbox/pruning internal/sandbox/image
git commit -m "fix(image,pruning): protect reused cache refs until loaded marker"
```

---

### Task 7: Update specs, docs, changelog, and review nits

**Files:**
- Modify: `.operator-shared/specs/runner-image/image-build.md`, `.operator-shared/specs/state/upgrade-state.md`, `.operator-shared/specs/state/state-model.md`, `.operator-shared/specs/vm/lifecycle.md`, `.operator-shared/specs/vm/reconfig-decision.md`, `.operator-shared/specs/configuration/dialog-answers.md`, `.operator-shared/specs/architecture/termio-ui.md`
- Modify: `docs/runner-image.md`, `docs/configuration/launcher.md`, `changelog.d/1278.added.md`
- Test: `internal/sandbox/prepare/prepare_sandbox_flow_test.go` (env fixture nit), `state/pending_image_lock_test.go`/`image/plan_test.go` (mutant coverage from tasks 5–6)

- [ ] **Step 1: Fix the env leak test nit**

In `TestPrepareSandboxRememberImageChoiceWritesUserConfig`, add `t.Setenv("AGENTS_SANDBOX_IMAGE_REBUILD", "")` before creating the fixture (clear inherited env).

Run: `go test ./internal/sandbox/prepare -run TestPrepareSandboxRememberImageChoiceWritesUserConfig -count=1`
Expected: PASS regardless of ambient `AGENTS_SANDBOX_IMAGE_REBUILD`.

- [ ] **Step 2: Update the owning specs and docs for the new contracts**

- `image-build.md`: one rebuild decision combining stale reasons and upgrade cause; background eligibility (current image exists, job lock free, registrar/store, not `--rebuild`/`--dry-run-vm`); non-running VM starts on current image; reconfig applies now on current image; offered marks only on explicit don't-offer; fail-closed locked recheck; `ReusedRef` retention; remove upgrade claim/release clauses; fix empty env vs config-file validation wording.
- `upgrade-state.md`: upgrade check yields a candidate without claiming; `offered_versions` is written only for explicit don't-offer-again; remove claim release/retirement clauses; update background upgrade description to unified decision.
- `state-model.md`: pending-image schema drops `Trigger`, adds `ReusedRef`; no offered_versions coupling; locks unchanged.
- `vm/lifecycle.md`: `resolve-version` no longer prompts/claims; `resolve-image-disposition` owns the single unified prompt and background registration; eligibility no longer requires running VM/no-recreate; background maintenance no HomeState writes/claim release; stage descriptions updated.
- `vm/reconfig-decision.md`: background choice never changes recreate/restart; reconfig applies on the current image this run.
- `dialog-answers.md`: one rebuild dialog for stale + upgrade causes; `image.rebuild` governs stale-only, upgrade always prompts interactively; skip is per-run and never remembered; explicit don't-offer marks offered version; remove "agent-upgrade prompt is separate" clause; fix empty env wording.
- `architecture/termio-ui.md`: add the `Progress` helper exception to the two-role narrowing rule (lines ~121–129).
- `docs/runner-image.md` and `docs/configuration/launcher.md`: rewrite the deferring-rebuild section/flag description for unified causes, non-running VM background, skip/don't-offer choices, and split the empty-env vs config-file rejection wording.
- `changelog.d/1278.added.md`: summarize unified dialog, background for non-running VMs, skip/don't-offer offered semantics.

- [ ] **Step 3: Verify docs/brain gates**

Run: `make check-docs`
Expected: PASS (`brain-check`, `docs-linkcheck`).

- [ ] **Step 4: Commit**

```bash
git add .operator-shared/specs docs changelog.d/1278.added.md internal/sandbox/prepare/prepare_sandbox_flow_test.go
git commit -m "docs: document unified image rebuild decision"
```

---

### Task 8: Final verification and retire plan docs

**Files:**
- Delete: `.operator-shared/plans/2026-12-21-unified-image-rebuild-decision.md`, `.operator-shared/plans/2026-12-21-unified-image-rebuild-decision-plan.md`
- Modify: `.operator-shared/catalog.md` (remove both plan entries)

- [ ] **Step 1: Run the full gate and focused race suites**

Run: `make fmt` (only if `validate-fmt` reports changes), then `make check`.
Expected: every target PASS; no lint/fmt/brain/docs failures.
Run: `go test -race ./internal/sandbox/prepare ./internal/sandbox/image ./internal/sandbox/state ./internal/sandbox/pruning ./internal/maintenance ./cmd/agents-sandbox`
Expected: PASS.

- [ ] **Step 2: Fold remaining durable clauses into specs and delete the plan docs**

Verify every contract clause from the design doc now lives in its owning spec (Task 7); delete both plan files and remove their catalog entries.

- [ ] **Step 3: Re-run docs gate and commit**

Run: `make check-docs`
Expected: PASS.

```bash
git add .operator-shared/plans .operator-shared/catalog.md
git commit -m "docs(plans): retire completed unified image rebuild plan"
```
