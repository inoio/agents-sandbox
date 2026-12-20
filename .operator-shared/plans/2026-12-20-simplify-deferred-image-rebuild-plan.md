# Simplify deferred runner-image rebuild Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Remove accidental complexity from PR #1278's deferred runner-image rebuild without changing behavior, state formats, lock identities, or UI contracts.

**Architecture:** Keep the existing stage pipeline and lock semantics. Collapse duplicated state/marker transitions into shared helpers, centralize upgrade-claim ownership in an `upgradeClaim` value, route prepare build/use bookkeeping through single helpers, replace the fresh-home sentinel volume with an explicit `HomeVolumePending` reconfig flag, and share lock polling plus test fixtures.

**Tech Stack:** Go 1.27, `go test -tags microsandbox_ffi_path`, `make fmt`, `make lint`, `make check`, Cobra/Viper launcher, microsandbox test doubles.

**Spec:** `.operator-shared/plans/2026-12-20-simplify-deferred-image-rebuild.md`

## Global Constraints

- No change to `image.rebuild` values/defaults (`now`, `background`, `ask`), prompts, config keys, flags, or output text.
- No change to `HomeState` or `pending-image.yaml` schemas, marker statuses/triggers, or lock names.
- Preserve stage order: `plan-image` → `ensure-home` → `resolve-image-disposition` → `ensure-image` → `plan-reconfig` → `ensure-vm` → `setup-sandbox`.
- `PlanImage` never builds except when deferring resolution requires it; `BuildImage` keeps the per-key image-build lock, recheck, and superseded-tag rejection.
- Keep the three lock identities separate: `image-build.lock`, `image-rebuild-job.lock`, `pending-image-prune.lock`.
- A building upgrade marker releases its offered claim only when the job lock is free; a built/loaded marker keeps its claim.
- Cancellation before Docker build success releases the claim and clears the marker; cancellation or inspection/load failure after build success keeps the completed build.
- A fresh home is created and prefilled from the final run image; `--dry-run` stays read-only and `--dry-run-vm` stays side-effect free.
- Use `make fmt`/`make lint`; never use `go fmt` or `go vet`.
- Each task ends with focused tests passing and a commit on `feat/1278-deferred-image-rebuild-simplify`.

## Review Focus

1. **Upgrade claim double/missed release:** a prepare failure after registering a background upgrade must release the offered claim exactly once; a successful build must keep it even when a later prepare stage fails.
2. **Background task release timing:** a background task that fails before building releases through its reporter; a task that built but failed/cancelled during load keeps the claim.
3. **Marker-clear race:** a marker replaced between the pre-lock check and the job-lock recheck must not be cleared by the stale decision.
4. **Fresh-home pending eligibility:** a running VM with no home mount stays eligible for background deferral, while a running VM with an existing home mount requires recreate; fresh prefill always uses the final image.
5. **Prune age boundary:** zero/negative age expires markers; fresh/old timestamps and future timestamps match the old `time.Since` boundary behavior.

---

### Task 1: Share pending-image liveness predicate

**Files:**
- Modify: `internal/sandbox/state/pending_image.go`
- Modify: `internal/sandbox/pruning/liveness.go`
- Test: `internal/sandbox/state/pending_image_test.go`
- Test: `internal/sandbox/pruning/liveness_test.go`

**Interfaces:**
- Produces: `func (p PendingImage) LiveAt(now time.Time, age time.Duration) bool`
- Removes: `state.pendingImageLiveAt`, `pruning.pendingImageLive`

- [ ] **Step 1: Add the state-level boundary test**

Add to `internal/sandbox/state/pending_image_test.go`:

```go
func TestPendingImageLiveAt(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name    string
		pending PendingImage
		age     time.Duration
		want    bool
	}{
		{name: "zero age is expired", pending: PendingImage{CreatedAt: now}, age: 0, want: false},
		{name: "negative age is expired", pending: PendingImage{CreatedAt: now}, age: -time.Second, want: false},
		{name: "zero age with future timestamp is expired", pending: PendingImage{CreatedAt: now.Add(time.Hour)}, age: 0, want: false},
		{name: "one unit age with future timestamp is live", pending: PendingImage{CreatedAt: now.Add(time.Hour)}, age: time.Nanosecond, want: true},
		{name: "zero timestamp is expired", pending: PendingImage{}, age: time.Hour, want: false},
		{name: "fresh timestamp is live", pending: PendingImage{CreatedAt: now}, age: time.Hour, want: true},
		{name: "old timestamp is expired", pending: PendingImage{CreatedAt: now.Add(-2 * time.Hour)}, age: time.Hour, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.pending.LiveAt(now, tc.age); got != tc.want {
				t.Errorf("LiveAt(%+v, %v, %v) = %v, want %v", tc.pending, now, tc.age, got, tc.want)
			}
		})
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/state -run '^TestPendingImageLiveAt$'`
Expected: FAIL (method `LiveAt` undefined).

- [ ] **Step 3: Implement `LiveAt` and use it from both packages**

In `internal/sandbox/state/pending_image.go`:

```go
// LiveAt reports whether p was created within age as of now. A non-positive
// age treats every marker as expired.
func (p PendingImage) LiveAt(now time.Time, age time.Duration) bool {
	if age <= 0 {
		return false
	}
	return now.Sub(p.CreatedAt) < age
}
```

- Replace `pendingImageLiveAt(pending, now, age)` in `ClearExpiredPendingImage` with `pending.LiveAt(now, age)` and delete `pendingImageLiveAt`.
- In `internal/sandbox/pruning/liveness.go`, replace every `pendingImageLive(pending, pruneState.Age)` with `pending.LiveAt(time.Now(), pruneState.Age)`, replace `pendingImageLive(pending, age)` in `pendingImageLiveForKey` similarly, and delete `pendingImageLive`.
- Delete `TestPendingImageLiveBoundaries` from `internal/sandbox/pruning/liveness_test.go` (superseded by the state test).

- [ ] **Step 4: Run focused tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/state -run 'TestPendingImage|TestClearExpired'`
Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/pruning -run 'TestPruneStatePendingImageQueries|TestKeepsPendingImageTable|TestClearExpiredPendingImages'`
Expected: PASS.

- [ ] **Step 5: Format and commit**

Run: `make fmt`
```bash
git add internal/sandbox/state/pending_image.go internal/sandbox/state/pending_image_test.go internal/sandbox/pruning/liveness.go internal/sandbox/pruning/liveness_test.go
git commit -m "refactor(state,pruning): share pending image age predicate"
```

---

### Task 2: Deduplicate marker release and marker-clear protocol

**Files:**
- Modify: `internal/sandbox/state/pending_image.go`
- Modify: `internal/sandbox/prepare/image_disposition.go`
- Test: `internal/sandbox/state/pending_image_test.go`
- Test: `internal/sandbox/prepare/image_disposition_test.go`

**Interfaces:**
- Produces (state): `func releasePendingImageOfferedLocked(k Key, pending PendingImage) error`
- Produces (prepare): `func clearPendingImageWhenJobIdle(k state.Key, matches func(state.PendingImage) bool, clearErrorMessage string, ui termio.Logger)`
- Produces (prepare): `func pendingImageSuperseded(pending state.PendingImage, desiredSource string) bool`
- Removes (prepare): `releaseAbortedBackgroundUpgrade`, `isSupersededPendingImage`, `isAdoptedPendingImage`

- [ ] **Step 1: Run the existing marker contract tests as the refactor baseline**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/state -run 'TestClearPendingImage|TestClearExpiredPendingImage'`
Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run 'TestReconcileSupersededPendingImage|TestClearAdoptedPendingImage'`
Expected: PASS.

- [ ] **Step 2: Extract the state helper**

In `internal/sandbox/state/pending_image.go` add:

```go
// releasePendingImageOfferedLocked releases the offered upgrade claim of a
// building upgrade reservation. The caller holds the key's home lock.
func releasePendingImageOfferedLocked(k Key, pending PendingImage) error {
	if pending.Status != PendingImageStatusBuilding ||
		pending.Trigger != PendingImageTriggerUpgrade ||
		pending.AgentVersion == "" {
		return nil
	}
	return removeOfferedVersionLocked(k, pending.AgentVersion)
}
```

Use it in both `ClearPendingImageReleasingOffered` and `ClearExpiredPendingImage`; preserve each function's existing control flow and error wrapping.

- [ ] **Step 3: Extract the prepare clear protocol**

In `internal/sandbox/prepare/image_disposition.go` add:

```go
func pendingImageMatches(k state.Key, matches func(state.PendingImage) bool, ui termio.Logger) bool {
	pending, err := state.ReadPendingImage(k)
	if err != nil {
		if errors.Is(err, state.ErrPendingImageNotFound) {
			return false
		}
		ui.Warnf("could not read pending image marker: %v (continuing)", err)
		return false
	}
	return matches(pending)
}

func clearPendingImageWhenJobIdle(
	k state.Key,
	matches func(state.PendingImage) bool,
	clearErrorMessage string,
	ui termio.Logger,
) {
	if !pendingImageMatches(k, matches, ui) {
		return
	}
	releaseJob, acquired, err := tryAcquirePendingImageJobLock(k)
	if err != nil {
		ui.Warnf("could not check background image job liveness: %v (continuing)", err)
		return
	}
	if !acquired {
		return
	}
	defer releaseJob()
	if !pendingImageMatches(k, matches, ui) {
		return
	}
	if err := state.ClearPendingImage(k); err != nil {
		ui.Warnf("%s: %v (continuing)", clearErrorMessage, err)
	}
}
```

- Rewrite `reconcileSupersededPendingImage` to keep its `skipVM || desiredSource == ""` guard, then call `clearPendingImageWhenJobIdle(k, func(pending state.PendingImage) bool { return pendingImageSuperseded(pending, desiredSource) }, "could not clear stale pending image marker", ui)`.
- Replace `isSupersededPendingImage(k, desiredSource, ui)` with `func pendingImageSuperseded(pending state.PendingImage, desiredSource string) bool` containing the same signature/preserved-upgrade conditions.
- Rewrite `clearAdoptedPendingImage` to keep its `skipVM || boot != vm.VMBootCreated` guard, then call `clearPendingImageWhenJobIdle(k, func(pending state.PendingImage) bool { return pendingImageMatchesRun(pending, info) }, "could not clear pending image marker", ui)`. Delete `isAdoptedPendingImage`.
- Delete `releaseAbortedBackgroundUpgrade`. In `image_disposition_test.go`, replace its three calls with direct `releaseOfferedVersion(key, "2.0.0", ...)` calls.

- [ ] **Step 4: Run focused tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/state -run 'TestClearPendingImage|TestClearExpiredPendingImage'`
Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run 'TestReconcileSupersededPendingImage|TestClearAdoptedPendingImage|TestPendingImageMatchesRun|TestBackgroundUpgrade'`
Expected: PASS.

- [ ] **Step 5: Format and commit**

Run: `make fmt`
```bash
git add internal/sandbox/state/pending_image.go internal/sandbox/prepare/image_disposition.go internal/sandbox/prepare/image_disposition_test.go
git commit -m "refactor(state,prepare): share pending image marker transitions"
```

---

### Task 3: Add the `upgradeClaim` value

**Files:**
- Modify: `internal/sandbox/prepare/upgrade.go`
- Test: `internal/sandbox/prepare/upgrade_test.go`

**Interfaces:**
- Produces: `type upgradeClaim struct { key state.Key; version string; released bool; committed bool }`
- Produces: `func newUpgradeClaim(k state.Key, version string) *upgradeClaim`
- Produces: `func (c *upgradeClaim) Commit()`
- Produces: `func (c *upgradeClaim) Release(logger warningLogger)`

- [ ] **Step 1: Write failing claim tests**

Add to `internal/sandbox/prepare/upgrade_test.go`:

```go
func TestUpgradeClaimReleaseRemovesOfferedVersionOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "claim-proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{OfferedVersions: []string{"2.0.0"}}); err != nil {
		t.Fatal(err)
	}
	ui := termiotest.NewTestMock(t)
	claim := newUpgradeClaim(k, "2.0.0")
	claim.Release(&ui)
	claim.Release(&ui)
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatal(err)
	}
	if hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want 2.0.0 released", hs.OfferedVersions)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want no warning on a successful release", ui.WarnCalls)
	}
}

func TestUpgradeClaimReleaseAfterCommitKeepsOfferedVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "claim-built-proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{OfferedVersions: []string{"2.0.0"}}); err != nil {
		t.Fatal(err)
	}
	claim := newUpgradeClaim(k, "2.0.0")
	claim.Commit()
	claim.Release(&termiotest.Mock{})
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatal(err)
	}
	if !hs.Offered("2.0.0") {
		t.Errorf("OfferedVersions = %v, want committed 2.0.0 kept", hs.OfferedVersions)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run '^TestUpgradeClaim'`
Expected: FAIL (`newUpgradeClaim` undefined).

- [ ] **Step 3: Implement `upgradeClaim`**

In `internal/sandbox/prepare/upgrade.go` add:

```go
// upgradeClaim owns the offered_versions claim of an accepted upgrade. Commit
// keeps the claim after a successful build; Release removes it unless the claim
// was committed or already released.
type upgradeClaim struct {
	key       state.Key
	version   string
	released  bool
	committed bool
}

func newUpgradeClaim(k state.Key, version string) *upgradeClaim {
	return &upgradeClaim{key: k, version: version}
}

func (c *upgradeClaim) Commit() {
	if c != nil {
		c.committed = true
	}
}

func (c *upgradeClaim) Release(logger warningLogger) {
	if c == nil || c.committed || c.released {
		return
	}
	c.released = true
	releaseOfferedVersion(c.key, c.version, logger)
}
```

Keep `releaseOfferedVersion` as the state-writing helper.

- [ ] **Step 4: Run focused tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run '^TestUpgradeClaim'`
Expected: PASS.

- [ ] **Step 5: Format and commit**

Run: `make fmt`
```bash
git add internal/sandbox/prepare/upgrade.go internal/sandbox/prepare/upgrade_test.go
git commit -m "refactor(prepare): add upgrade claim owner"
```

---

### Task 4: Replace upgrade booleans with the claim owner

**Files:**
- Modify: `internal/sandbox/prepare/upgrade.go`
- Modify: `internal/sandbox/prepare/prepare.go`
- Modify: `internal/sandbox/prepare/image_disposition.go`
- Test: `internal/sandbox/prepare/upgrade_test.go`
- Test: `internal/sandbox/prepare/prepare_test.go`
- Test: `internal/sandbox/prepare/prepare_sandbox_flow_test.go`

**Interfaces:**
- Produces:
  ```go
  type acceptedUpgrade struct {
      targetVersion string
      background    bool
      claim         *upgradeClaim
  }
  type buildVersionResult struct {
      version        string
      accepted       *acceptedUpgrade
      offeredVersion string
  }
  type versionDecision struct {
      buildVersion   string
      userProvided   bool
      accepted       *acceptedUpgrade
      offeredVersion string
  }
  func (v versionDecision) commitAcceptedUpgrade()
  func (v versionDecision) releaseAcceptedUpgrade(logger warningLogger)
  ```
- Removes: `buildVersionResult.shallUpgrade/backgroundUpgrade/backgroundVersion`; `versionDecision.shallUpgrade/backgroundUpgrade/backgroundVersion`; `imageDecision.backgroundUpgradeRegistered/upgradeBuilt/upgradeClaimReleased`; `releaseFailedBackgroundUpgrade`.

- [ ] **Step 1: Update the result/decision types and constructors**

In `internal/sandbox/prepare/upgrade.go`:
- Define `acceptedUpgrade` and the new `buildVersionResult`.
- Change `buildVersionResultFor(version, offered)` to return `buildVersionResult{version: version, offeredVersion: offered}` (nil `accepted`).
- In `resolveBuildVersion`:
  - `upgradeNow` returns `version: latest`, `accepted: &acceptedUpgrade{targetVersion: latest, background: false, claim: newUpgradeClaim(k, latest)}`, `offeredVersion: latest`.
  - `upgradeBackground` returns `version: current`, `accepted: &acceptedUpgrade{targetVersion: latest, background: true, claim: newUpgradeClaim(k, latest)}`, `offeredVersion: latest`.
  - Keep the decline/keep path as `buildVersionResultFor(current, latest)`.

In `internal/sandbox/prepare/prepare.go`:
- Define `versionDecision` with `buildVersion`, `userProvided`, `accepted`, `offeredVersion`.
- Add:
  ```go
  func (v versionDecision) commitAcceptedUpgrade() {
      if v.accepted != nil {
          v.accepted.claim.Commit()
      }
  }

  func (v versionDecision) releaseAcceptedUpgrade(logger warningLogger) {
      if v.accepted != nil {
          v.accepted.claim.Release(logger)
      }
  }
  ```
- Update `resolveVersionStage` to map `result.accepted` into `versionDecision.accepted`.

- [ ] **Step 2: Replace every boolean use in prepare/disposition**

In `internal/sandbox/prepare/prepare.go` and `image_disposition.go`:
- Replace `version.shallUpgrade || version.backgroundUpgrade` with `version.accepted != nil`.
- Replace `version.backgroundUpgrade` with `version.accepted != nil && version.accepted.background`.
- Replace `version.shallUpgrade` with `version.accepted != nil && !version.accepted.background`.
- Replace `version.backgroundVersion` with `version.accepted.targetVersion`.
- Replace every `decision.upgradeBuilt = true` assignment with `version.commitAcceptedUpgrade()`.
- Replace every pre-build build-error release with `version.releaseAcceptedUpgrade(ui)`; remove `decision.upgradeClaimReleased` bookkeeping.
- Replace `releaseFailedBackgroundUpgrade(k, version, decision, ui)` with `version.releaseAcceptedUpgrade(ui)` in `PrepareSandbox`'s lifecycle error branch and delete the old function.
- In `resolveBackgroundUpgradeDisposition`, pass the claim callback to `registerBackgroundBuild`:
  ```go
  func(_ context.Context, reporter termio.Reporter) {
      version.accepted.claim.Release(reporter)
  }
  ```
  and delete `decision.backgroundUpgradeRegistered = true`.
- Remove the three upgrade booleans from `imageDecision` and all struct literals that set them.
- Make `planImageStage.fail` call `version.releaseAcceptedUpgrade(ui)` without setting decision flags.

- [ ] **Step 3: Update tests to the new fields**

Across `upgrade_test.go`, `prepare_test.go`, and `prepare_sandbox_flow_test.go`:
- `result.shallUpgrade` → `result.accepted != nil && !result.accepted.background`
- `result.backgroundUpgrade` → `result.accepted != nil && result.accepted.background`
- `result.backgroundVersion` → `result.accepted.targetVersion` (after asserting `accepted != nil`)
- Construct accepted decisions in test literals as:
  ```go
  versionDecision{
      buildVersion: "1.0.0",
      offeredVersion: "2.0.0",
      accepted: &acceptedUpgrade{
          targetVersion: "2.0.0",
          background:    true,
          claim:         newUpgradeClaim(key, "2.0.0"),
      },
  }
  ```
  Use the key that owns the seeded `HomeState`; when a test only checks image behavior, `newUpgradeClaim(state.Key{}, "2.0.0")` is sufficient as long as no release occurs.

- [ ] **Step 4: Run focused and flow claim tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run 'TestResolveBuildVersion|TestUpgradeClaim|TestPrepareSandboxUpgrade|TestPrepareSandboxSyncUpgrade|TestBackgroundUpgrade|TestMaterializeImageDecision|TestPlanImageStage'`
Expected: PASS. In particular, existing tests for background prepare failure, sync failure before build, and built-before-later-failure must still pass unchanged in intent.

- [ ] **Step 5: Format and commit**

Run: `make fmt`
```bash
git add internal/sandbox/prepare/upgrade.go internal/sandbox/prepare/prepare.go internal/sandbox/prepare/image_disposition.go internal/sandbox/prepare/upgrade_test.go internal/sandbox/prepare/prepare_test.go internal/sandbox/prepare/prepare_sandbox_flow_test.go
git commit -m "refactor(prepare): own upgrade claims through one claim value"
```

---

### Task 5: Deduplicate prepare build and image-use bookkeeping

**Files:**
- Modify: `internal/sandbox/prepare/prepare.go`
- Test: `internal/sandbox/prepare/prepare_test.go`

**Interfaces:**
- Produces: `func recordImageUse(k state.Key, info image.ImageInfo, home *preparedHome, assessment reconfigAssessment, skipVM bool, ui termio.Logger)`
- Reuses: `buildPlannedImage(ctx, dclient, session, version, decision, ui) (image.ImageInfo, error)` as the single build-and-record path.

- [ ] **Step 1: Add a regression test for the shared image-use recorder**

Add to `internal/sandbox/prepare/prepare_test.go`:

```go
func TestRecordImageUsePersistsVersionAndAlignsFreshHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := testVMKey()
	if err := seedHomeState(k, state.HomeState{
		HomeVolume: "home-vol", ImageDigest: "sha256:old", AgentVersion: "1.0.0",
		AgentSource: state.AgentSourceTool,
	}); err != nil {
		t.Fatal(err)
	}
	home := preparedHome{
		homeState:  state.HomeState{HomeVolume: "home-vol", ImageDigest: "sha256:old"},
		freshState: true,
	}
	assessment := reconfigAssessment{}
	ui := termiotest.NewTestMock(t)
	recordImageUse(k, image.ImageInfo{Digest: "sha256:new", AgentVersion: "2.0.0"}, &home, assessment, false, &ui)
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatal(err)
	}
	if hs.AgentVersion != "2.0.0" || hs.ImageDigest != "sha256:new" {
		t.Errorf("HomeState version/digest = (%q, %q), want (2.0.0, sha256:new)", hs.AgentVersion, hs.ImageDigest)
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run '^TestRecordImageUsePersistsVersionAndAlignsFreshHome$'`
Expected: FAIL (`recordImageUse` undefined).

- [ ] **Step 3: Implement `recordImageUse` and route both build paths through `buildPlannedImage`**

Add to `internal/sandbox/prepare/prepare.go`:

```go
func recordImageUse(
	k state.Key,
	info image.ImageInfo,
	home *preparedHome,
	assessment reconfigAssessment,
	skipVM bool,
	ui termio.Logger,
) {
	persistAgentVersion(k, info.AgentVersion, ui)
	if !skipVM && home.freshState && assessment.live.handle == nil {
		alignFreshHomeImage(k, info.Digest, home, ui)
	}
}
```

- In `materializeImageDecision`'s build branch, replace the inline `persistAgentVersion` plus `alignFreshHomeImage` block with `recordImageUse(session.key, info, home, assessment, skipVM, ui)` when `!home.pendingHomeCreate`.
- In `finishNoBuildImageDecision`, replace the duplicated persistence/alignment block with `recordImageUse(session.key, decision.RunInfo, home, assessment, skipVM, ui)` under the existing condition (`decision.Disposition == imageDispositionNow && !decision.Materialized && version.accepted != nil && version.accepted.background && !home.pendingHomeCreate`).
- In `planImageStage`'s missing-image path, call `buildPlannedImage(ctx, dclient, session, version, &decision, ui)` instead of duplicating `image.BuildImage`, claim release/commit, verbose rebuild log, and decision field updates. On error, return `imageDecision{}, err` so the zero-decision error contract stays unchanged; keep the `fail` helper only for planning-stage errors.

- [ ] **Step 4: Run focused tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run 'TestRecordImageUse|TestMaterializeImageDecision|TestPlanImageStage|TestPrepareSandboxFreshState|TestPrepareSandboxFreshHome'`
Expected: PASS.

- [ ] **Step 5: Format and commit**

Run: `make fmt`
```bash
git add internal/sandbox/prepare/prepare.go internal/sandbox/prepare/prepare_test.go
git commit -m "refactor(prepare): share image build and use bookkeeping"
```

---

### Task 6: Remove deadcode-ignored prepare wrappers

**Files:**
- Modify: `internal/sandbox/prepare/prepare.go`
- Modify: `internal/sandbox/prepare/helpers_test.go`
- Test: `internal/sandbox/prepare/prepare_test.go`

**Interfaces:**
- Produces (test-only): `func planReconfigForTest(t *testing.T, ctx context.Context, paths configpaths.ConfigPaths, session sessionIdentity, imageInfo image.ImageInfo, home preparedHome, skipVM bool, opts options.RunOptions, ui termio.UI) (reconfigPlan, error)`
- Removes: `ensureImageStage`, `ensureImageHook`, `planReconfigStage`, `planImageAndReconcile`, `ensureImageForRun`

- [ ] **Step 1: Add the test-only plan helper and migrate tests**

Add to `internal/sandbox/prepare/helpers_test.go`:

```go
func planReconfigForTest(
	t *testing.T,
	ctx context.Context,
	paths configpaths.ConfigPaths,
	session sessionIdentity,
	imageInfo image.ImageInfo,
	home preparedHome,
	skipVM bool,
	opts options.RunOptions,
	ui termio.UI,
) (reconfigPlan, error) {
	t.Helper()
	assessment, err := assessReconfig(ctx, paths, session, home, skipVM, opts, ui)
	if err != nil {
		return reconfigPlan{}, err
	}
	return planReconfigFromAssessment(ctx, paths, session, imageInfo, home, assessment, skipVM, ui)
}
```

Replace every `planReconfigStage(...)` call in `internal/sandbox/prepare/prepare_test.go` with `planReconfigForTest(t, ...)`.

- [ ] **Step 2: Run the migrated tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run 'TestPlanReconfig|TestResolveReconfig'`
Expected: PASS.

- [ ] **Step 3: Inline wrappers and delete deadcode seams**

In `internal/sandbox/prepare/prepare.go`:
- In `PrepareSandbox`'s plan-image stage closure, call `planImageStage(...)` then, on success, `reconcileSupersededPendingImage(session.key, decision.Plan.DockerfileID, skipVM, ui)` directly. Delete `planImageAndReconcile`.
- In the ensure-image stage closure, call `materializeImageDecision(...)`, then `commitPendingFreshHome(...)` directly. Delete `ensureImageForRun`.
- Delete `ensureImageStage` and `ensureImageHook` plus the comment referencing `ensureImageStage`.
- Delete `planReconfigStage` and its `deadcode:ignore`/`nolint` comments.
- Delete `TestEnsureImageStagePassesTheSessionBindRoot` from `prepare_test.go`; `TestBuildOptionsCarriesTheProjectBindRoot` remains the bind-root contract test. If coverage drops on `planRunnerImage`, add a focused `planRunnerImage` test that asserts the returned plan uses the session bind root without reintroducing a production wrapper.

- [ ] **Step 4: Run focused tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run 'TestPlanReconfig|TestEnsureImage|TestPlanImage|TestPrepareSandboxStopsAtTheFailingStage'`
Expected: PASS.

- [ ] **Step 5: Format and commit**

Run: `make fmt`
```bash
git add internal/sandbox/prepare/prepare.go internal/sandbox/prepare/helpers_test.go internal/sandbox/prepare/prepare_test.go
git commit -m "refactor(prepare): remove test-only stage wrappers"
```

---

### Task 7: Replace the pending fresh-home sentinel with an explicit flag

**Files:**
- Modify: `internal/sandbox/reconfig/plan.go`
- Modify: `internal/sandbox/prepare/prepare.go`
- Modify: `internal/sandbox/prepare/reconfig.go`
- Test: `internal/sandbox/reconfig/plan_test.go`
- Test: `internal/sandbox/prepare/reconfig_test.go`
- Test: `internal/sandbox/prepare/prepare_test.go`
- Test: `internal/sandbox/prepare/prepare_sandbox_flow_test.go`
- Test: `internal/sandbox/prepare/helpers_test.go`

**Interfaces:**
- Produces: `reconfig.ChangeFlags.HomeVolumePending bool`
- Produces: `func buildReconfigPlan(opts options.RunOptions, imageInfo image.ImageInfo, homeVol string, homeVolumePending bool, hs state.HomeState, cfs *reprovision.ConfigFiles, env envsecret.EnvSecrets, live liveProjectVM) (*reconfig.Plan, bool)`
- Produces: `func resolveReconfigDecision(ctx context.Context, volumes *volume.Manager, k state.Key, opts options.RunOptions, imageInfo image.ImageInfo, homeVol string, homeVolumePending bool, hs state.HomeState, cfs *reprovision.ConfigFiles, env envsecret.EnvSecrets, live liveProjectVM, homePolicy volume.ImageChangePolicy, ui termio.UI) (reconfigDecision, error)`
- Removes: `freshHomeSentinelHomeVolume` constant and sentinel string.

- [ ] **Step 1: Add failing reconfig plan tests**

Add to `internal/sandbox/reconfig/plan_test.go`:

```go
func TestPlanReconfigPendingHomeVolumeRecreatesOnlyWhenHomeMounted(t *testing.T) {
	mounted := &msb.SandboxConfig{
		Image: naming.RunnerImageRef(planSlug, "opencode"),
		Volumes: map[string]msb.MountConfig{
			mounts.VMHomeDir: {Named: "agents-sandbox-home-proj-old"},
		},
	}
	plan := PlanReconfig(mounted, planImage(), options.RunOptions{},
		ChangeFlags{HomeVolumePending: true}, "")
	if !plan.Recreate {
		t.Fatal("expected Recreate for a pending fresh home when the live VM has a home mount")
	}
	found := false
	for _, c := range plan.Changes {
		if c.Label == "home volume" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected a 'home volume' change label, got %+v", plan.Changes)
	}

	unmounted := &msb.SandboxConfig{Image: naming.RunnerImageRef(planSlug, "opencode")}
	if PlanReconfig(unmounted, planImage(), options.RunOptions{},
		ChangeFlags{HomeVolumePending: true}, "").Recreate {
		t.Fatal("expected no Recreate for a pending fresh home when the live VM has no home mount")
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/reconfig -run '^TestPlanReconfigPendingHomeVolumeRecreatesOnlyWhenHomeMounted$'`
Expected: FAIL (unknown field `HomeVolumePending`).

- [ ] **Step 3: Implement the explicit pending-home flag**

In `internal/sandbox/reconfig/plan.go`:
- Add to `ChangeFlags`:
  ```go
  // HomeVolumePending reports that the run will create a fresh home volume
  // later; any live VM already mounting a home volume must be recreated.
  HomeVolumePending bool
  ```
- In `PlanReconfig`, replace the single `homeVolumeChange(cfg, homeVol)` condition with:
  ```go
  if flags.HomeVolumePending {
      if home, ok := cfg.Volumes[mounts.VMHomeDir]; ok {
          d.addRecreate(Change{Label: changeLabelHomeVolume, Old: home.Named})
      }
  } else if homeVolumeChange(cfg, homeVol) {
      d.addRecreate(Change{
          Label: changeLabelHomeVolume,
          Old:   cfg.Volumes[mounts.VMHomeDir].Named,
          New:   homeVol,
      })
  }
  ```

In `internal/sandbox/prepare/prepare.go`:
- Delete `const freshHomeSentinelHomeVolume`.
- In `ensureHomeForRun`'s `create` branch return `homeVolume: ""` and `homeState: fingerprints.Apply(state.NewHomeState("", decision.RunInfo.Digest))`; keep `pendingHomeCreate: true`.

In `internal/sandbox/prepare/reconfig.go`:
- Add `homeVolumePending bool` to `buildReconfigPlan` and `resolveReconfigDecision` signatures at the positions above.
- In `buildReconfigPlan`, pass `HomeVolumePending: homeVolumePending` in `reconfig.ChangeFlags`.
- In `imageDeferralEligible`, pass `home.pendingHomeCreate` to `buildReconfigPlan`.
- In `planReconfigFromAssessment`, pass `home.pendingHomeCreate` to `resolveReconfigDecision`.
- Update `helpers_test.go` `readAndResolveReconfigDecision` (pass `false`) and all direct `resolveReconfigDecision` calls in `reconfig_test.go` (pass `false` unless the test is specifically exercising pending home).

- [ ] **Step 4: Add prepare pending-home eligibility regression coverage**

In `internal/sandbox/prepare/prepare_test.go`, extend the existing `TestImageDeferralEligible` table with a case whose live VM config has a home mount and `preparedHome{homeVolume: "", pendingHomeCreate: true}` expecting `false`, and one whose live VM has no home mount expecting `true`. Keep the existing fresh-home flow tests unchanged; they pin prefill from the final image and background disposition behavior.

- [ ] **Step 5: Run focused tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/reconfig -run 'TestPlanReconfig'`
Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run 'TestImageDeferralEligible|TestPrepareSandboxFreshHome|TestPrepareSandboxFreshState|TestResolveReconfig'`
Expected: PASS.

- [ ] **Step 6: Format and commit**

Run: `make fmt`
```bash
git add internal/sandbox/reconfig/plan.go internal/sandbox/reconfig/plan_test.go internal/sandbox/prepare/prepare.go internal/sandbox/prepare/reconfig.go internal/sandbox/prepare/reconfig_test.go internal/sandbox/prepare/prepare_test.go internal/sandbox/prepare/prepare_sandbox_flow_test.go internal/sandbox/prepare/helpers_test.go
git commit -m "refactor(prepare,reconfig): make pending fresh home explicit"
```

---

### Task 8: Share cancellable lock polling

**Files:**
- Modify: `internal/hostlock/hostlock.go`
- Create: `internal/hostlock/poll.go`
- Test: `internal/hostlock/poll_test.go`
- Modify: `internal/sandbox/state/pending_image_lock.go`
- Modify: `internal/sandbox/state/imagebuildlock.go`

**Interfaces:**
- Produces:
  ```go
  func PollAcquire(ctx context.Context, interval time.Duration, try func() (release func(), acquired bool, err error)) (func(), bool, error)
  func TryAcquireExclusive(dir, name string) (func(), bool, error)
  ```
- `PollAcquire` retries `try` on `acquired=false, err=nil` after `interval`; returns immediately on acquisition, error, or `ctx.Done()`. A context end returns `ctx.Err()`.

- [ ] **Step 1: Write failing hostlock tests**

Create `internal/hostlock/poll_test.go`:

```go
func TestPollAcquireRetriesUntilAcquired(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	attempts := 0
	release, acquired, err := PollAcquire(ctx, time.Millisecond, func() (func(), bool, error) {
		attempts++
		if attempts < 3 {
			return nil, false, nil
		}
		return func() {}, true, nil
	})
	if err != nil || !acquired || release == nil || attempts != 3 {
		t.Fatalf("PollAcquire = (%v, %v, %v, attempts=%d), want acquired on attempt 3", release, acquired, err, attempts)
	}
}

func TestPollAcquireHonorsContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, acquired, err := PollAcquire(ctx, time.Millisecond, func() (func(), bool, error) {
		return nil, false, nil
	})
	if acquired || !errors.Is(err, context.Canceled) {
		t.Fatalf("PollAcquire = (acquired=%v, err=%v), want context.Canceled", acquired, err)
	}
}

func TestPollAcquireReturnsTryError(t *testing.T) {
	want := errors.New("try boom")
	_, acquired, err := PollAcquire(context.Background(), time.Millisecond, func() (func(), bool, error) {
		return nil, false, want
	})
	if acquired || !errors.Is(err, want) {
		t.Fatalf("PollAcquire = (acquired=%v, err=%v), want %v", acquired, err, want)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/hostlock -run '^TestPollAcquire'`
Expected: FAIL (`PollAcquire` undefined).

- [ ] **Step 3: Implement the hostlock helpers and migrate callers**

In `internal/hostlock/poll.go` implement `PollAcquire`; in `internal/hostlock/hostlock.go` implement `TryAcquireExclusive`: open `dir/name` (mkdir 0700, file 0600 like `acquire`), call `ExclusiveNonBlocking`; on `IsContention` close the file and return `nil, false, nil`; on other error return wrapped error; on success return release closure, true, nil.

Then:
- `AcquirePendingImagePruneLock`: replace its inline loop with:
  ```go
  release, acquired, err := hostlock.PollAcquire(ctx, pendingImageLockPoll, func() (func(), bool, error) {
      return hostlock.TryAcquireExclusive(dir, pendingImagePruneLockName)
  })
  ```
  Wrap a non-nil error as `"acquire pending image lock: %w"`. `acquired` must be true whenever `err == nil` and `ctx.Err() == nil`.
- `AcquireImageBuildLock`: keep the `holdLockPath`/`releaseLockPath` registry calls, and replace the inline open/flock loop with `hostlock.PollAcquire(ctx, imageBuildLockPoll, func() (func(), bool, error) { return lockImageBuild(k, false) })`. Release the registry entry on any non-acquired return.
- `AcquirePendingImageJobLock`: run `hostlock.PollAcquire` under `pollCtx, cancel := context.WithTimeout(ctx, pendingImageJobLockRetryWindow)` with `pendingImageJobLockRetryInterval`; when `PollAcquire` returns `context.DeadlineExceeded` while `ctx.Err() == nil`, return `nil, false, nil` (persistent contention contract). Propagate parent cancellation and try errors unchanged. Delete the manual loop.

- [ ] **Step 4: Run focused lock tests**

Run: `go test -tags microsandbox_ffi_path ./internal/hostlock -run 'TestPollAcquire|TestAcquire|TestExclusive|TestIsContention'`
Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/state -run 'TestPendingImage|TestAcquireImageBuildLock|TestImageBuildLock|TestProjectVMLock'`
Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image -run 'TestBuildImage|TestPlanImage|TestMaterializeBackground'`
Expected: PASS; existing lock error wrapping and cancellation assertions must remain intact.

- [ ] **Step 5: Format and commit**

Run: `make fmt`
```bash
git add internal/hostlock/hostlock.go internal/hostlock/poll.go internal/hostlock/poll_test.go internal/sandbox/state/pending_image_lock.go internal/sandbox/state/imagebuildlock.go
git commit -m "refactor(hostlock,state): share cancellable polling acquisition"
```

---

### Task 9: Consolidate prepare flow test fixtures

**Files:**
- Modify: `internal/sandbox/prepare/prepare_sandbox_flow_test.go`

**Interfaces:**
- Produces (test-only):
  ```go
  type runningProjectVMFixture struct {
      existing     *msbtest.MockSandboxHandle
      created      *msbtest.MockSandbox
      connectCalls *int
  }
  func installRunningProjectVM(t *testing.T, key state.Key, imageRef string) runningProjectVMFixture
  func seedRunnerImageHomeState(t *testing.T, key state.Key, homeVol, imageDigest, agentVersion string, baseOpts options.RunOptions)
  func withBackgroundTaskCapture(opts *options.RunOptions) *[]registeredBackgroundTask
  ```

- [ ] **Step 1: Extract the shared fixture helpers**

In `internal/sandbox/prepare/prepare_sandbox_flow_test.go`:
- Add `installRunningProjectVM`: creates the shared shell-out map (`dockerdBinaryCheckCmd` result), the running `MockSandboxHandle` with `Name_: vm.ProjectVMName(key)`, `Status_: msb.SandboxStatusRunning`, `Cfg: &msb.SandboxConfig{Image: imageRef}`, a `ConnectOrStartFn` that increments the returned `connectCalls` pointer and returns the connect sandbox, and the created `MockSandbox`; return all three.
- Add `seedRunnerImageHomeState`: calls `loadEnvFingerprints(baseOpts, &seedUI)` with `termiotest.NewTestMock(t)` and seeds `HomeState{HomeVolume: homeVol, ImageDigest: imageDigest, AgentVersion: agentVersion, AgentSource: state.AgentSourceTool, EnvState: fingerprints.Env, SecretState: fingerprints.Secret, NetworkState: fingerprints.Network, MountState: fingerprints.Mount}` via `seedHomeState`.
- Add `withBackgroundTaskCapture`: sets `opts.RegisterMaintenance = captureBackgroundTasks(...)` and returns the captured slice pointer. Replace the repeated three-line capture declarations in the flow tests with:
  ```go
  tasks := withBackgroundTaskCapture(&opts)
  ```
  (or construct `opts` then call it). Update assertions from `*tasks` to `*tasks` / use the returned pointer consistently; keep existing assertions about task names and execution.

- [ ] **Step 2: Refactor the three installers to use the helpers**

Replace the duplicated setup in `installBackgroundImageFixture`, `installUpgradeBackgroundFixture`, and `installFreshHomeStaleImageFixture`:
- Use `installRunningProjectVM(t, key, oldRef)` for the shared VM handle/created sandbox/shell-out/connect counter; wire each fixture's `GetSandboxFn`/`MsbMock` as before around the returned handles.
- Use `seedRunnerImageHomeState(t, key, "home-vol", oldDigest, "1.0.0", baseOpts)` in the background and upgrade fixtures; the fresh-home fixture keeps its no-state setup.
- Keep all fixture-specific Docker label/digest behavior and fields unchanged so existing tests need no behavior changes.

- [ ] **Step 3: Run the affected flow tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run 'TestPrepareSandbox(Background|Upgrade|Keep|Now|Fresh|Stale|Configured|Elastic)|TestBackgroundUpgrade|TestPreview|TestPlanReconnect'`
Expected: PASS. If the regex misses existing cases, run `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run 'TestPrepareSandbox'` and the `TestBackgroundUpgrade` tests.

- [ ] **Step 4: Format and commit**

Run: `make fmt`
```bash
git add internal/sandbox/prepare/prepare_sandbox_flow_test.go
git commit -m "test(prepare): share deferred image rebuild fixtures"
```

---

### Task 10: Final verification

**Files:**
- Read: `.operator-shared/plans/2026-12-20-simplify-deferred-image-rebuild.md`
- Read: `.operator-shared/plans/2026-12-20-simplify-deferred-image-rebuild-plan.md`

- [ ] **Step 1: Run focused race tests**

Run:
```bash
go test -tags microsandbox_ffi_path -race ./internal/maintenance ./internal/sandbox/image ./internal/sandbox/prepare ./internal/sandbox/state ./internal/sandbox/pruning
```
Expected: PASS.

- [ ] **Step 2: Run the repository gate**

Run: `make check`
Expected: all targets PASS (or run `make fmt` first if `validate-fmt` reports unformatted files).

- [ ] **Step 3: Verify no stale wrappers or sentinel references remain**

Run:
```bash
grep -R "freshHomeSentinelHomeVolume\|deadcode:ignore reason=\"eager EnsureImage\|deadcode:ignore reason=\"plan-reconfig stage wrapper\|releaseAbortedBackgroundUpgrade\|backgroundUpgradeRegistered\|upgradeClaimReleased" internal/ || true
```
Expected: no matches.

- [ ] **Step 4: Update the plan status only if requested**

Do not delete the spec or plan until the work lands and the durable clauses are checked into the owning specs. If the work is landed in a PR, follow the repository's plan-deletion rule from `guides/operator-brain-maintenance.md`.
