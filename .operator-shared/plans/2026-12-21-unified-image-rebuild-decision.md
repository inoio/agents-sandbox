# Unified runner-image rebuild decision

**Date:** 2026-12-21
**Context:** Rework of PR #1278 (`feat(image): defer runner-image rebuilds to background`, parked for
review churn). This design supersedes the two-decision-path shape in that PR before merge.

## Intent

Runner-image rebuilds have two independent decision paths today: the stale-image disposition
(`image.rebuild = now | background | ask`) and the agent-upgrade prompt (`promptUpgrade`, extended by
PR #1278 with a background choice). Both lead to the same background image job, but each has its own
prompt, eligibility check, target planning, and state bookkeeping. The upgrade path also carries an
`offered_versions` claim that is committed or released across background failures, recovery, and
pruning — the source of most of the review churn.

The user sees one question about one stale image. Make the agent-version upgrade one more build
cause in that same stale-image decision, shown once, with the same three actions: rebuild now,
rebuild in background while starting/keeping the current image, or skip this rebuild. Background
must also be eligible when the project VM is not running: start/recreate the VM on the current
image and build the new image behind the session for the next start.

## Goals

- One rebuild-decision dialog per run that lists every cause: silent image staleness reasons and an
  available agent-version upgrade.
- Same three actions across causes: rebuild now, start/keep the current image and rebuild in
  background, or skip this run.
- Background is eligible whenever a current image exists and the session can start on it, including
  a stopped VM or no VM (start/recreate on the current image, build the new one in the background).
- Delete the background-upgrade claim lifecycle (`acceptedUpgrade`, `upgradeClaim`,
  `ClearPendingImageReleasingOffered`, `onBuildFailure`, upgrade-trigger claim reconciliation).
- Keep existing safety contracts: `--dry-run` is read-only, `--dry-run-vm` is side-effect free and
  never registers background work, `--no-rebuild` keeps its reuse-with-warning path, fresh-home
  prefill uses the image actually started this run, background output stays off the attached
  terminal until drain, and pruning cannot reclaim a pending or building image.

## Non-goals

- Changing how build reasons are computed (`dockerfile-id`, base-image comparison, uid/gid, tool
  version, DinD) or adding new trigger sources.
- Making `image.rebuild = now | background` silently change the agent version in non-interactive or
  default runs. The agent upgrade remains an explicit interactive decision.
- Removing `offered_versions` entirely: it still suppresses an upgrade the user explicitly chose not
  to be offered again.
- Changing the generic dialog-answer remember contract (`offerRememberImageRebuild` under `ask`).

## Constraints

- Stages keep their order: `resolve-identity` → `resolve-version` → `plan-image` → `ensure-home` →
  `resolve-image-disposition` → `ensure-image` → `plan-reconfig` → `ensure-vm` → `setup-sandbox`
  (see `specs/vm/lifecycle.md`).
- `resolve-version` still owns agent-version precedence: user-provided agent (ignores pin), explicit
  `--agent-version` pin, image-label recovery, recorded `agent_version` cache, `--no-rebuild`, and
  the upgrade check. It no longer prompts.
- Only `prepare` drives the decision; `image` exposes planning and background materialization; the
  maintenance group owns the outliving task.
- `pending-image.yaml` is a transient sidecar for adoption/prune protection, not durable home state;
  no `HomeState` schema change.
- The work also closes the PR #1278 review findings that survive this redesign: deferred publication
  must fail closed when the locked re-check's inspection fails, and the cache ref reused by the load
  must be protected before the `loaded` marker is written.

## Approaches considered

1. **Merge the prompts but keep the upgrade claim lifecycle (rejected).** Move `promptUpgrade` into
   the disposition dialog while keeping pre-prompt `offered_versions` claims and their
   release/commit transitions. Smaller diff, but preserves the crash-window and claim-reconciliation
   code that produced the churn.
2. **Unified rebuild decision at `resolve-image-disposition`, with `offered_versions` written only on
   an explicit "don't offer again" choice (chosen).** Upgrade becomes a cause; one target plan is
   chosen; the claim lifecycle is deleted because a failed build is simply re-offered next run and a
   successful build updates the image label/baseline. Background eligibility widens to any existing
   current image (the user's amendment).
3. **Let `image.rebuild` govern the agent upgrade too, including silent background/default-now
   upgrades (rejected).** Would make the default `now` silently change the agent version and would
   reduce the upgrade to a policy value, losing the explicit per-version choice.

## Design

### One cause model

At the decision point, the candidate rebuild has:

- **Stale causes:** `ImagePlan.Reasons` from planning the current agent version (`project Dockerfile
  changed`, `base image updated`, `host user changed`, tool version changed, Docker-in-Docker toggled,
  etc.). `NeedsBuild` is true when any stale cause exists.
- **Upgrade cause:** the current recovered agent version `X`, a newer available release `Y`, and Y
  not already in `HomeState.offered_versions`, only when the agent has an upgrade checker, the agent
  is tool-managed (not user-provided), no explicit `--agent-version` pin exists, `--no-rebuild` is
  unset, and no live pending-image marker already targets Y. The upgrade check is the existing
  `checkAgentUpgrade`/`agentLatestVersionFor` path; it still updates the machine-global version cache
  and warns instead of failing on network errors.
- **Target plan:** if an upgrade cause exists and the action builds (now or background), the build
  target is the plan for `Y` (reuse `planRunnerImage(..., targetVersion, ...)` with no second network
  lookup). Otherwise the target is the current-version plan. Skip builds nothing.
- **No current image:** a build is mandatory before the session can start. An upgrade cause still
  offers only the version decision (build latest now vs keep current version now); background and
  skip-with-no-build are not offered.

### Stage changes

- **`resolve-version`** becomes a non-interactive resolver: reconcile a dead pending marker (now only
  job-lock proof + clear, no offered-claim release), apply version precedence, recover the baseline
  from image label/state, run the upgrade check and read the offered set, and return `current`,
  optional `upgrade` candidate `{current, latest}`, and whether the current image exists. It does not
  prompt, does not write `offered_versions`, and does not create an `acceptedUpgrade`.
- **`plan-image`** plans the current version as today, materializing only when no current image
  exists (with the no-current-image version choice, if any, resolved first). It reports the plan and
  stale reasons.
- **`resolve-image-disposition`** owns the single decision. After `assessReconfig`, it computes one
  eligibility result and one cause list (stale reasons plus upgrade cause), resolves the target plan
  if an upgrade cause exists, and applies policy/dialog rules below. It returns the chosen target
  plan, action (`now`, `background`, `keep`), whether to mark the upgrade version as offered, and any
  remember-answer opportunity. Background registration happens here for the chosen target.
- **`ensure-image`** materializes the chosen target when the action is `now`; keeps the current image
  for `background`/`keep`; commits the deferred fresh home from the image actually used; records the
  final agent version and, only for an explicit "don't offer again", the offered mark (including the
  deferred fresh-home case).

### Dialog and policy rules

- **Single dialog.** When interactive and a decision is needed, show one dialog listing all causes
  (stale reason lines plus `agent X → Y available`) with choices:
  - `Rebuild now` (builds the target — Y if an upgrade cause exists — before continuing);
  - `Reconnect and rebuild in background` (omitted when ineligible: no current image, no background
    registrar/image store, `--rebuild`, or `--dry-run-vm`);
  - `Skip this rebuild` (keep the current image/version for this run only; never persisted);
  - `Skip and don't offer this agent upgrade again` (only when an upgrade cause exists; keeps the
    current image/version this run and records `Y` in `offered_versions`).
- **Stale-only causes obey `image.rebuild`:**
  - `now` (default/unset): rebuild now without a dialog;
  - `background`: defer without a dialog when eligible, otherwise build now and report the final
    `now` outcome as today;
  - `ask`: show the dialog when eligible/decision needed; non-interactive and ineligible keep the
    existing fallback to `now`.
- **Upgrade cause always prompts interactively**, regardless of `image.rebuild`, so the default
  `now` never silently changes the agent version. When an upgrade cause and stale causes are both
  present, the single dialog above covers both; a rebuild action targets Y, and skip covers both.
- **Non-interactive upgrade cause:** keep the current version and print the existing informational
  line; a simultaneous stale cause still follows `image.rebuild` for the current version (now/building
  the stale current target, or an explicit configured background deferral). Never auto-accept Y.
- **`--rebuild`** forces a rebuild now (no background option), and that forced stale rebuild is
  never skipped: with an upgrade cause the single dialog offers `Rebuild now with Y` or
  `Rebuild now with X and don't offer Y again` (today's Keep semantics, marking the offered version
  so it is not offered again). Without an upgrade cause it builds the current-version plan now
  without a dialog. This preserves today's behavior that a forced rebuild does not suppress the
  upgrade check.
- **`--dry-run-vm`/`skipVM`** never registers background work, never writes markers or offered
  versions, and keeps its side-effect-free prompts/fallbacks. **`--dry-run`** uses
  `PreviewSandbox` and performs no network check, prompt, or write.
- **Existing remember offer:** after choosing `now`/`background` under configured `ask`, keep the
  existing optional remember-config confirmation; the rebuild question itself is asked once.

### Background eligibility

Background is eligible when all of the following hold:

- a current image exists for this run (the session can start on it);
- a maintenance registrar and background image store are available;
- the per-key background-job lock is free at disposition (probed; a live job for another target
  omits the background option, leaving now/skip available — the existing job is not replaced and the
  user is never promised a second background build the task would later reject);
- `--rebuild` is unset and no changed explicit `--agent-version` forces an eager rebuild;
- not `--dry-run-vm`.

The project VM's liveness and whether reconfig requires a recreate no longer gate background, and
the background choice never changes the reconfig decision: `plan-reconfig`/`ensure-vm` apply the
same recreate/restart and home action they would apply on the current image this run; only the
image build/adoption is deferred.

- **Running VM, no recreate/restart:** keep the running VM on its current image; build the target in
  background.
- **Running VM, reconfig requires recreate/restart (for example an accepted memory/disk raise or a
  config/mount change):** apply that recreate/restart on the current image this run so the session
  starts with the desired reconfiguration, and build the target in background for a later start.
- **Stopped VM or no VM:** start/recreate the VM on the current image with this run's desired reconfig
  (memory/disk raise, config, mounts) and register the background build; the rebuilt image is
  adopted on a later start through the normal Docker tag / pending-marker adoption path.
- **Fresh home:** create/prefill it in `ensure-image` from the current image used this run; the
  background image is adopted on a later start under the normal home-volume policy.
- **In-progress background build:** a live pending-image marker targeting Y suppresses a duplicate
  upgrade cause. A live job for a different target (for example a background stale-X rebuild) makes
  background ineligible for this decision, so only now/skip (and don't-offer-again) are shown; the
  task-time job-lock rejection remains a last-resort race guard, not a promise made to the user.

### Offered-version bookkeeping without claims

- `offered_versions` is written only when the user explicitly chooses "don't offer this agent
  upgrade again" (or an equivalent explicit keep/no-remind answer for that version). It is never
  written merely because the prompt was shown or because a rebuild was accepted.
- Remove `acceptedUpgrade`, `upgradeClaim`, `commitAcceptedUpgrade`/`releaseAcceptedUpgrade`,
  `ClearPendingImageReleasingOffered`, `releasePendingImageOfferedLocked`,
  `retireAbandonedUpgradeMarker`'s claim release, the upgrade-trigger claim branches in
  `ClearExpiredPendingImage` and startup marker reconciliation, and whole-run
  `releaseAcceptedUpgrade` error cleanup. Marking only an explicit remember choice lets the cleanup
  in `resolve-version`/`ClearPendingImage` stay uniform and removes the crash window between marker
  clear and offer release.
- A failed or cancelled rebuild (now or background, before or after Docker build success) does not
  write an offered mark, so the upgrade is offered again on a later start. A successful build moves
  the image label/baseline to Y, so the normal comparison stops offering it.
- A stale-only background job and an upgrade background job share one marker and materializer;
  trigger/status differences that only existed for claim handling are removed (the marker may keep a
  descriptive field, but recovery/prune no longer branch on upgrade vs stale).

### Shared pending-image fixes carried in

- **Fail-closed deferred publication:** the locked re-check in `image.BuildImage` must distinguish an
  image-inspection error from an absent tag. A deferred plan must refuse to publish (or build over)
  when the re-check cannot establish the current tag state; inspect errors must not become
  "absence". Cover `tagChangedSincePlan` and the error path with tests that kill the surviving
  mutants.
- **Protect the reused cache ref:** when `EnsureLoaded` may reuse a name/legacy cache ref whose digest
  matches, record/protect the ref the load will use in the pending marker before loading begins (or
  hold the pending-image coordination lock across selection and marker write), so a concurrent prune
  cannot remove it before the `loaded` marker names it. The live-job protection must not rely on a
  building marker alone.
- **Review nits:** clear `AGENTS_SANDBOX_IMAGE_REBUILD` in the affected flow test fixture; fix the
  `termio-ui` `Progress` narrowing-rule exception and the empty-env vs empty-config-file validation
  wording in the owning specs/docs.

### Compatibility and cleanup

- The PR #1278 branch is reworked; merge/rebase with current `main` (conflicts in
  `cmd/agents-sandbox/commands_cli.go`, `internal/sandbox/prepare/prepare.go`,
  `internal/sandbox/prepare/prepare_test.go`) before review.
- Update the owning specs and docs: `specs/runner-image/image-build.md`, `specs/state/upgrade-state.md`,
  `specs/state/state-model.md`, `specs/vm/lifecycle.md`, `specs/vm/reconfig-decision.md`,
  `specs/configuration/dialog-answers.md`, `specs/architecture/termio-ui.md`, `docs/runner-image.md`,
  `docs/configuration/launcher.md`, and the #1278 changelog fragment. Fold durable clauses into
  those specs and delete this plan when the work lands.
- Tests to add/adjust: unified causes in one dialog (stale-only, upgrade-only, both), non-running VM
  starts on stale image + background build, reconfig-recreate background eligibility, fresh-home
  prefill with background, explicit don't-remind persists without pre-prompt claims, failed rebuild
  re-offers, live marker suppresses duplicate offer, deferred publication inspect-error fail-closed,
  reused-ref prune race, no-background on `--dry-run-vm`/`--rebuild`, and removal of claim-specific
  tests replaced by the simpler offered-mark tests. Run `make check` and focused `-race` suites.

## Left to the builder

- Exact dispatch shape between `resolve-version`, `plan-image`, and `resolve-image-disposition` for
  the no-current-image upgrade version choice, preserving the mandatory first build and existing
  home-resolution ordering.
- Exact marker field cleanup (whether to drop the `Trigger` field or retain it descriptively) and
  the precise locking sequence for protecting a reused cache ref.
- Migrating the existing test suite/fixtures that encode the old upgrade prompt and claim lifecycle.
