# Simplify deferred runner-image rebuild implementation

**Goal:** Reduce the accidental complexity introduced by PR #1278 without changing its user-visible behavior, state schema, or concurrency safety contracts.

**Base:** `feat/1278-deferred-image-rebuild-simplify` at PR #1278 head (`1f4bf213f`). This is a refactor-and-tests effort on top of the feature, not a behavioral redesign.

## Intent

PR #1278 is 16,290 added lines: ~3,335 production, ~12,610 tests, ~345 docs/specs. Most of the production complexity sits in four coupled mechanisms:

- upgrade `offered_versions` claim lifecycle across prepare stages;
- pending-image markers, three lock families, and prune/recovery coordination;
- the `PrepareSandbox` stage split and deferred fresh-home creation;
- background task outliving and result reporting.

The goal is to remove duplicated transitions, wrapper layers, sentinel state, and repeated test scaffolding while preserving the contracts in:

- [`specs/runner-image/image-build.md`](../specs/runner-image/image-build.md)
- [`specs/state/upgrade-state.md`](../specs/state/upgrade-state.md)
- [`specs/vm/lifecycle.md`](../specs/vm/lifecycle.md)
- [`specs/configuration/dialog-answers.md`](../specs/configuration/dialog-answers.md)

## Goals

- Give upgrade-claim release one owner and one explicit lifecycle.
- Collapse duplicated marker-release, liveness, build-result, and image-use bookkeeping.
- Remove prepare-stage wrappers and test-only seams once tests use the live pipeline.
- Eliminate the artificial pending-fresh-home volume identity if it can be replaced with an explicit "home not created yet" input.
- Share lock-acquisition polling and test fixtures instead of repeating them.

## Non-goals

- No change to `image.rebuild` values/defaults, prompts, config keys, flags, or output text.
- No change to `HomeState` or `pending-image.yaml` schemas, marker statuses/triggers, or lock names.
- No change to stage order (`plan-image` → `ensure-home` → `resolve-image-disposition` → `ensure-image` → `plan-reconfig` → `ensure-vm`).
- No weakening of pruning retention, crash recovery, cancellation distinction, or upgrade-claim release semantics.
- No merging of lock families or replacement of the background error taxonomy without separate evidence and design.

## Invariants that must survive every phase

- `PlanImage` never builds except when deferring resolution requires it; `BuildImage` acquires the per-key image-build lock, rechecks, skips an already-current concurrent build, and rejects a superseded deferred publish.
- A live background job holds the per-key job lock for its lifetime; marker mutations take the shared coordination lock; destructive pruning takes it exclusively across refresh and sweeps.
- A `building` upgrade marker releases its offered claim only when the job lock is free and only for a building upgrade reservation. A `built`/`loaded` marker keeps its claim for adoption.
- Cancellation before Docker build success releases the claim and clears the marker; cancellation or inspection/load failure after Docker build success keeps the completed build for the next start.
- A fresh home is created and prefilled from the final run image, never a stale image replaced later; `--dry-run` stays read-only and `--dry-run-vm` stays side-effect free.
- Background output is replayed only after attach; Ctrl-C during the session cancels the task without changing session exit status.

## Approaches considered

1. **Incremental behavior-preserving cleanup on top of #1278 (chosen).** Ordered small phases, each independently testable and revertable. Highest reviewability, lowest risk; costs several commits and some temporary coexistence of old/new helpers.
2. **One broad redesign of claim, fresh-home, and lock models together.** Fewer files touched twice and a cleaner final shape, but a large risky diff across safety-critical concurrency code and hard review against #1278.
3. **Tests-only trim.** Shrinks the diff quickly but leaves production duplication and fragile state transitions untouched. Rejected.

## Ordered simplification spec

Ordering is by dependency and risk: local, mechanical dedup first; ownership modeling next; structural sentinel removal isolated; lock and test harness cleanup last so APIs are settled. Each phase must pass `make check` and keep all behavioral flow tests.

### Phase 1 — Local state and disposition dedup

Low risk, no public API change.

- `internal/sandbox/state/pending_image.go`: extract the shared "building upgrade marker releases offered version" locked transition used by `ClearPendingImageReleasingOffered` and `ClearExpiredPendingImage`.
- Share one pending-image age predicate between `state.pendingImageLiveAt` and `pruning.pendingImageLive` instead of maintaining two copies.
- `internal/sandbox/prepare/image_disposition.go`: extract the shared "check job lock, re-read marker, clear, warn" protocol used by `reconcileSupersededPendingImage` and `clearAdoptedPendingImage`, keeping each predicate separate.
- Delete the one-line `releaseAbortedBackgroundUpgrade` wrapper and call `releaseOfferedVersion` directly.

**Exit:** no duplicated building-upgrade claim rule, no duplicated pending-image age calculation, and one marker-clear protocol in prepare.

### Phase 2 — One owner for the upgrade claim

Medium risk; touches the safety-critical claim timing.

- Replace the boolean matrix across `versionDecision` and `imageDecision` (`shallUpgrade`, `backgroundUpgrade`, `backgroundUpgradeRegistered`, `upgradeBuilt`, `upgradeClaimReleased`) with a small claim value carrying key, version, and owner state, with explicit acquire/commit/release operations.
- Make one owner responsible for release on pre-build failure or cancellation, including prepare failure before the background task starts. The background task callback should receive the release operation rather than re-deriving it.
- Preserve the distinction between a claim registered for background, a claim already released by the task, and a claim committed by a successful build.

**Exit:** release is invoked through one owner, no cross-stage booleans encode claim ownership, and claim behavior is covered by a compact decision table replacing scattered branch tests.

### Phase 3 — Prepare build/use bookkeeping and wrapper removal

Medium risk, contained to `internal/sandbox/prepare`.

- Extract one helper for "build planned image and record the result" so `planImageStage`'s missing-image fallback and `buildPlannedImage` do not duplicate `image.BuildImage`, claim release/commit, `upgradeBuilt`, `RunInfo`, and verbose reporting.
- Extract one helper for "record final image use on an existing/fresh home" so `materializeImageDecision` and `finishNoBuildImageDecision` do not duplicate `persistAgentVersion` and `alignFreshHomeImage` conditions.
- Migrate tests off `ensureImageStage` and `planReconfigStage`, then delete those `//deadcode:ignore` wrappers. Inline pass-through helpers such as `resolveIdentityAndMounts`, `planImageAndReconcile`, `planRunnerImage`, and `ensureImageForRun` where no test seam needs them.

**Exit:** one build-result transition path, one image-use recording path, and no deadcode-ignored stage wrappers in `prepare`.

### Phase 4 — Replace the fresh-home sentinel with explicit state

Higher risk and the largest conceptual change; isolate in its own commit/PR if review grows.

- Remove `freshHomeSentinelHomeVolume` and the provisional `HomeState`/volume pair from `ensureHomeForRun`.
- Pass an explicit "fresh home pending" fact into deferral eligibility and reconfig planning instead of making a fake volume force ineligibility.
- Create/prefill the volume once after `ensure-image` settles the final image; retain the digest-alignment behavior where it is still required, or delete `alignFreshHomeImage` if the explicit model makes it unnecessary.
- Keep coverage for `--dry-run-vm`, recovered home, concurrent first run, and stale-image fresh-home prefill ordering.

**Exit:** no synthetic volume name acts as control state; fresh-home creation still commits before `plan-reconfig`/`ensure-vm` and uses the final image.

### Phase 5 — Lock boilerplate and test-harness consolidation

Mechanical cleanup after production APIs settle.

- Extract the repeated cancellable hostlock polling loop shared by `AcquireImageBuildLock`, `AcquirePendingImagePruneLock`, and `AcquirePendingImageJobLock` (likely in `internal/hostlock`). Keep the three lock identities and semantics separate.
- Consolidate repeated test fixtures in `prepare_sandbox_flow_test.go` (`installBackgroundImageFixture`, `installUpgradeBackgroundFixture`, `installFreshHomeStaleImageFixture`) and the repeated CLI/mock setup into shared helpers.
- Reduce branch-test duplication in disposition, upgrade, pruning, and marker tests with table-driven cases; keep the lock-coordination, cancellation, recovery, adoption, and prune-race tests because they cover the real safety surface.

**Exit:** one polling helper, shared fixtures, no repeated 100+ line setup blocks, and no loss of named behavioral flow coverage.

## Deferred or rejected candidates

- **Merge `image-build.lock` and `image-rebuild-job.lock`:** overlapping but not equivalent (build serialization vs background-job liveness). Requires its own concurrency design; do not fold into cleanup.
- **Replace `BackgroundBuildKeptError`/`errBuiltImageInspectionFailed` with a different outcome model:** works today and is documented; low payoff, non-trivial churn.
- **Rewrite `maintenance.Group.Drain` concurrency:** `drainBounded`/`drainOutliving` have a similar timeout pattern, but the behavior is tested and small; leave unless the shared-poller work makes a helper natural.
- **Collapse `agentLatestVersion`/build-version resolvers:** explicitly forbidden by `specs/state/upgrade-state.md` because no resolver is reachable from every entry path.

## Verification

- Run `make check` after every phase; run focused `-race` tests for `internal/maintenance`, `internal/sandbox/image`, `internal/sandbox/prepare`, `internal/sandbox/state`, and `internal/sandbox/pruning`.
- Preserve/rename (do not delete) the behavioral flow coverage: reconnect without building, background adoption/recreate, keep, `now` trace, raise-forces-recreate fallback, VM-disappearance rerun, preview read-only, post-session wait/Ctrl-C, pending-marker lock coordination/recovery/retention/adoption, background-upgrade claim release, and configured-answer fallback reporting.
- Review focus for every phase: double release or missed release of `offered_versions`, marker/prune races, job-lock vs build-lock ordering, and fresh-home/image ordering.
- If a phase changes a documented symbol or contract, update the owning spec and run `make brain-check`. Delete this plan once the work lands and its durable clauses are in the owning specs.
