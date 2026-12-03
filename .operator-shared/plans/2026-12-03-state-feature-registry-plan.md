# State Feature-Owned Markers Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move each feature marker's accessors and policy out of `internal/sandbox/state` into its owning package, leaving `state` as the document schema, locked-transaction core, and a documented feature registry.

**Architecture:** The YAML wire types and their fields stay in `state`; only the accessor functions move. Accessors that run inside an already-open transaction become pure functions over `*state.RootState`; standalone accessors keep owning their `WithHomeState`/`WithRootState` call. `volume` also takes ownership of the adoption-claim key format with a typed `AdoptionClaim`, so `pruning` stops parsing the persisted key itself.

**Tech Stack:** Go 1.27, `go.yaml.in/yaml/v4`, existing `state` transaction primitives, `configpathstest` for test roots.

**Spec:** `.operator-shared/plans/2026-12-03-state-feature-registry-design.md`

## Global Constraints

- No schema version bump and no data migration: the persisted YAML shape is unchanged (`HomeStateSchema` stays 5, `RootStateSchema` stays 4).
- `state` keeps every wire type and document field named in the spec; only accessors move.
- Never open a second lock inside an open `WithRootState`/`WithHomeState` closure (flock is not reentrant). Pure accessors take the document pointer; transactional accessors take the key/slug.
- Preserve the existing guards byte-for-byte in behavior: skip when no state exists, compare-and-set on `SeenAt`/`OOMSeenAt`, idempotent declines, best-effort warnings.
- Follow `AGENTS.md`: `golangci-lint` (never `go vet`), `make fmt`, `make lint`; tests live in the owner package and are named after their unit.
- Work in a dedicated worktree, not `/workspace/main`.

## Review Focus

These are the failure modes most likely to bite; each has a test in its owning task.

1. A moved accessor called inside an already-open root transaction must not open its own (self-deadlock) — Task 5, 6, 7.
2. `ClearAdoptedHomeVolume("", ...)` must remain a no-op before taking the root lock, even with a corrupt root document — Task 9.
3. Moving the accessors must not change the persisted document: the schema pin tests still pass with no version bump — Task 10.
4. `cmd`'s `config learn` and the msb journey harness must still read/seed the learn session after it leaves `state` — Task 1.
5. An agent-scoped purge must still match an adoption claim by its key's agent after `pruning` switches to the typed claim — Task 8.

---

## File Structure

Created:

- `internal/sandbox/learn/session_state.go` (+ `_test.go`)
- `internal/sandbox/analyser/declines.go` (+ `_test.go`)
- `internal/firstrun/first_run_state.go` (+ `_test.go`)
- `internal/sandbox/resourceproposal/resource_pressure_state.go`, `disk_pressure_state.go` (+ `_test.go` each)
- `internal/sandbox/runtimemigration/migrations.go` (+ `_test.go`)
- `internal/projecttrust/approval_state.go` (+ `_test.go`)
- `internal/sandbox/volume/adoption_claims.go`, `recovered_home_volume.go` (+ `_test.go` each)

Modified (accessors removed, types retained):

- `internal/sandbox/state/*.go` — `learn_session.go`, `learn_decline.go`, `firstrun.go`, `resource_pressure.go`, `disk_pressure.go`, `project_trust.go`, `root.go`, `schema.go`

Modified (callers):

- `internal/sandbox/learn/{run.go,prompt.go}`, `internal/sandbox/analyser/apply.go`,
  `internal/firstrun/{firstrun.go,prompt.go}`,
  `internal/sandbox/resourceproposal/{detect.go,disk.go}`,
  `internal/sandbox/runtimemigration/{copy.go,notice.go,offer.go}`,
  `internal/projecttrust/approval.go`,
  `internal/sandbox/vm/adopt.go`,
  `internal/sandbox/volume/state.go`,
  `internal/sandbox/pruning/{candidates.go,purge.go,volumes.go}`,
  `cmd/agents-sandbox/commands_config.go`, `cmd/agents-sandbox/cli_config_test.go`,
  `cmd/agents-sandbox/commands_cli_test.go`,
  `test/msb/journeys/steps_learn.go`, `test/msb/journeys/steps_learn_test.go`

---

### Task 1: Learn-session accessors

**Files:**
- Create: `internal/sandbox/learn/session_state.go`
- Create: `internal/sandbox/learn/session_state_test.go`
- Modify: `internal/sandbox/state/learn_session.go` (types only)
- Modify: `internal/sandbox/learn/run.go:36`, `internal/sandbox/learn/prompt.go:164`
- Modify: `internal/sandbox/learn/run_test.go`, `internal/sandbox/learn/prompt_test.go`
- Modify: `cmd/agents-sandbox/commands_config.go:364-365`, `cmd/agents-sandbox/cli_config_test.go`
- Modify: `test/msb/journeys/steps_learn.go:159`, `test/msb/journeys/steps_learn_test.go:54`

**Interfaces:**
- Produces: `learn.RecordSession(k state.Key, s state.LearnSession) error`, `learn.ReadSession(k state.Key) (state.LearnSession, bool, error)`, `learn.ClearSession(k state.Key) error`
- Consumes: `state.WithHomeState`, `state.ReadState`, `state.Key`, `state.LearnSession`, `state.ErrStateNotFound`

- [ ] **Step 1: Move the failing tests**

Move `TestLearnSessionRoundTrips`, `TestLearnSessionAbsentIsFalse`,
`TestClearLearnSessionIsNoOpWhenAbsent`, and
`TestReadLearnSessionReportsAnUnreadableState` from
`internal/sandbox/state/learn_session_test.go` into
`internal/sandbox/learn/session_state_test.go` (package `learn`). Keep
`TestLearnSessionDroppedFromYAMLWhenAbsent` in `state` (it asserts the wire
shape).

Rewrite calls to `RecordLearnSession`/`ReadLearnSession`/`ClearLearnSession` as
`RecordSession`/`ReadSession`/`ClearSession`. Seed a state through
`state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) { cur.HomeVolume = "vol"; return true, nil })`
instead of `writeState`. For the unreadable-state test, create a directory at
`filepath.Join(state.KeyDir(k), "state.yaml")` with `os.MkdirAll`. Use
`state.ReadState` and `state.ErrStateNotFound`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sandbox/learn/ -run 'TestLearnSession|TestClearLearnSession|TestReadLearnSession' -count=1`
Expected: FAIL/compile error, `undefined: RecordSession` (and the other two).

- [ ] **Step 3: Implement the accessors and update callers**

Create `internal/sandbox/learn/session_state.go` with the three functions; move
the bodies from `state/learn_session.go` and replace `WithHomeState`→
`state.WithHomeState`, `ReadState`→`state.ReadState`,
`ErrStateNotFound`→`state.ErrStateNotFound`, `HomeState`→`state.HomeState`,
`Key`→`state.Key`. Leave only `LearnSession` and `LearnManifestEntry` in the
`state` file.

In `learn/run.go`, `var recordLearnSession = RecordSession`. In `learn/prompt.go`,
call `ClearSession(in.Key)`. In `learn` tests, `state.ReadLearnSession`→
`ReadSession`.

In `cmd/agents-sandbox/commands_config.go`, bind
`learnReadSession = learn.ReadSession` and
`learnClearSession = learn.ClearSession`. In `cli_config_test.go`, use
`learn.RecordSession`/`learn.ReadSession`. In
`test/msb/journeys/steps_learn.go` use `learn.RecordSession`; in
`steps_learn_test.go` use `learn.ReadSession`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/sandbox/learn/... ./internal/sandbox/state/... ./cmd/agents-sandbox/... -count=1`
Expected: PASS. Then compile the msb harness:
`go test -tags msb -run '^$' ./test/msb/journeys/...`
Expected: `[no tests to run]`, compile only.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/learn internal/sandbox/state/learn_session.go cmd/agents-sandbox test/msb/journeys
git commit -m "refactor(learn): own the learn-session state accessors"
```

---

### Task 2: Learn-decline accessors

**Files:**
- Create: `internal/sandbox/analyser/declines.go`
- Create: `internal/sandbox/analyser/declines_test.go`
- Modify: `internal/sandbox/state/learn_decline.go` (types only)
- Modify: `internal/sandbox/analyser/apply.go:118,209`, `internal/sandbox/analyser/apply_test.go`

**Interfaces:**
- Produces (unexported, package `analyser`): `recordLearnDecline(slug, evidenceHash string) error`, `learnDeclined(slug, evidenceHash string) (bool, error)`
- Consumes: `state.WithRootState`, `state.RootState.LearnDeclines`, `state.LearnDecline`

- [ ] **Step 1: Move the failing tests**

Move `TestLearnDecline`, `TestRecordLearnDeclineIsIdempotent`,
`TestRecordLearnDeclineDistinctHashesAccumulate`,
`TestLearnDeclineAbsentIsNotDeclined`,
`TestLearnDeclinedSurfacesACorruptDocument`, and
`TestRecordLearnDeclineAbsentDocumentCreatesTheRegistry` into
`analyser/declines_test.go`. Keep `TestRootStateOmitsEmptyLearnDeclines` and
`TestLearnDeclineWireKeys` in `state` (wire shape).

Replace `writeRootState` seeding with
`state.WithRootState(true, func(txn *state.RootTxn) error { …; return txn.Commit() })`
and `rootStateFile()` with
`filepath.Join(configpaths.Get().UserStateDir(), "state.yaml")`. Calls become
`recordLearnDecline`/`learnDeclined`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sandbox/analyser/ -run 'TestLearnDecline|TestRecordLearnDecline|TestLearnDeclined' -count=1`
Expected: FAIL/compile error, `undefined: recordLearnDecline`.

- [ ] **Step 3: Implement and update callers**

Create `analyser/declines.go` with the two transactional accessors plus pure
helpers `learnDeclinedFor(root *state.RootState, slug, hash string) bool` and
`addLearnDecline(root *state.RootState, slug string, decline state.LearnDecline)`.
Leave only the `LearnDecline` type in `state/learn_decline.go`.

In `analyser/apply.go`, replace `state.LearnDeclined`→`learnDeclined` and
`state.RecordLearnDecline`→`recordLearnDecline`. Update `apply_test.go` likewise.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/sandbox/analyser/... ./internal/sandbox/state/... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/analyser internal/sandbox/state/learn_decline.go
git commit -m "refactor(analyser): own the learn-decline state accessors"
```

---

### Task 3: First-run accessors

**Files:**
- Create: `internal/firstrun/first_run_state.go`
- Create: `internal/firstrun/first_run_state_test.go`
- Modify: `internal/sandbox/state/firstrun.go` (types only)
- Modify: `internal/firstrun/firstrun.go:97`, `internal/firstrun/prompt.go:81`, `internal/firstrun/firstrun_test.go`, `internal/firstrun/prompt_test.go`
- Modify: `cmd/agents-sandbox/commands_cli_test.go:156`

**Interfaces:**
- Produces: `firstrun.ReadFirstRun(slug, agentName string) (state.FirstRunRecord, bool, error)`, `firstrun.recordFirstRun(slug, agentName string, record state.FirstRunRecord) error`
- Consumes: `state.WithRootState`, `state.RootState.FirstRuns`, `state.FirstRunRecord`, `state.FirstRunChoice`

- [ ] **Step 1: Move the failing tests**

Move every test in `internal/sandbox/state/firstrun_test.go` except
`TestFirstRunDroppedFromYAMLWhenAbsent` (wire shape) into
`firstrun/first_run_state_test.go`, rewriting `RecordFirstRun`→`recordFirstRun`
and `ReadFirstRun`→`ReadFirstRun`. Replace `writeRootState`/`rootStateFile`
helpers as in Task 2.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/firstrun/ -run 'TestFirstRun|TestReadFirstRun|TestRecordFirstRun' -count=1`
Expected: FAIL/compile error, `undefined: recordFirstRun`.

- [ ] **Step 3: Implement and update callers**

Create `first_run_state.go` with the exported read and unexported record, moving
the two pure helpers (`firstRunKey`, `firstRun`, `setFirstRun`) there from
`state/firstrun.go`. Leave the types and constants in `state`.

Update `firstrun/firstrun.go` (`state.ReadFirstRun`→`ReadFirstRun`),
`firstrun/prompt.go` (`state.RecordFirstRun`→`recordFirstRun`), the two
firstrun tests, and `cmd/agents-sandbox/commands_cli_test.go`
(`state.ReadFirstRun`→`firstrun.ReadFirstRun`).

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/firstrun/... ./internal/sandbox/state/... ./cmd/agents-sandbox/... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/firstrun internal/sandbox/state/firstrun.go cmd/agents-sandbox/commands_cli_test.go
git commit -m "refactor(firstrun): own the first-run state accessors"
```

---

### Task 4: Resource and disk-pressure accessors

**Files:**
- Create: `internal/sandbox/resourceproposal/resource_pressure_state.go`, `disk_pressure_state.go`
- Create: `internal/sandbox/resourceproposal/resource_pressure_state_test.go`, `disk_pressure_state_test.go`
- Modify: `internal/sandbox/state/resource_pressure.go`, `disk_pressure.go` (types only)
- Modify: `internal/sandbox/resourceproposal/detect.go:388,397`, `disk.go:298,307,313`
- Modify: `internal/sandbox/resourceproposal/detect_test.go`, `disk_test.go`

**Interfaces:**
- Produces (unexported): `recordResourcePressure(k state.Key, rp state.ResourcePressureState) error`, `markResourcePressureOffered(k state.Key, seenAt, at time.Time) error`, `recordDiskPressure(k state.Key, kind string, ds state.DiskPressureState) (state.DiskPressureState, error)`, `markDiskPressureOffered(k state.Key, kind string, seenAt, at time.Time) error`, `clearDiskPressure(k state.Key, kind string, seenAt time.Time) error`
- Consumes: `state.WithHomeState`, `state.Key`, the two marker types

- [ ] **Step 1: Move the failing tests**

Move all tests from `state/resource_pressure_test.go` and
`state/disk_pressure_test.go` into the two new `resourceproposal` test files,
rewriting the function names to the unexported ones and the state-seeding
helpers to `state.WithHomeState` (Task 1's pattern). Preserve every existing
case (missing state, unchanged marker, newer hit, other kinds, unreadable
state).

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sandbox/resourceproposal/ -run 'TestRecordResourcePressure|TestMarkResourcePressure|TestRecordDiskPressure|TestMarkDiskPressure|TestClearDiskPressure|TestDiskPressureWriters' -count=1`
Expected: FAIL/compile error, `undefined: recordResourcePressure`.

- [ ] **Step 3: Implement and update callers**

Move the bodies from the `state` files, replacing `WithHomeState` with
`state.WithHomeState` and type names with the `state.` prefix. Keep the
`gomutants` disable comments with their guards. Leave only the types in
`state`.

Update `resourceproposal/detect.go` and `disk.go` to the unexported names, and
the package tests.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/sandbox/resourceproposal/... ./internal/sandbox/state/... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/resourceproposal internal/sandbox/state/resource_pressure.go internal/sandbox/state/disk_pressure.go
git commit -m "refactor(resourceproposal): own the pressure state accessors"
```

---

### Task 5: Runtime-migration accessors

**Files:**
- Create: `internal/sandbox/runtimemigration/migrations.go`
- Create: `internal/sandbox/runtimemigration/migrations_test.go`
- Modify: `internal/sandbox/state/root.go` (remove the two methods; keep `Migration`)
- Modify: `internal/sandbox/runtimemigration/{copy.go,notice.go,offer.go,offer_test.go}`
- Modify: `internal/sandbox/state/root_test.go` (remove moved tests)

**Interfaces:**
- Produces (unexported): `migration(root *state.RootState, name string) (state.Migration, bool)`, `setMigration(root *state.RootState, name string, m state.Migration)`
- Consumes: `state.RootState.Migrations`, `state.Migration`, `state.MigrationStatus`

- [ ] **Step 1: Move the failing tests**

Move `TestMigrationAbsentIsPending`, `TestSetMigrationInitializesRegistry`,
`TestMigrationAcknowledgedRoundTrips`, `TestMigrationRegistryRoundTrip`, and
`TestWithRootStatePreservesOtherMigrations` from `state/root_test.go` into
`runtimemigration/migrations_test.go`. Keep `TestMigrationWireKeys` in `state`
(wire shape). Rewrite `RootState.Migration`/`SetMigration` to
`migration(root, …)`/`setMigration(root, …)`, and seed through
`state.WithRootState` instead of `writeRootState`.

Add a test that calls `setMigration` inside an open `state.WithRootState`
closure and commits, asserting it completes (no self-deadlock):

```go
func TestSetMigrationRunsInsideAnOpenRootTransaction(t *testing.T) {
    // WithRootState(... setMigration(txn.State(), "runtime_home", ...); txn.Commit())
    // must return without a lock error and the value must read back.
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sandbox/runtimemigration/ -run 'TestMigration|TestSetMigration|TestWithRootStatePreserves' -count=1`
Expected: FAIL/compile error, `undefined: setMigration`.

- [ ] **Step 3: Implement and update callers**

Create `migrations.go` with the two pure functions. Remove
`RootState.Migration`/`SetMigration` from `state/root.go`. Update
`runtimemigration/copy.go`, `notice.go`, `offer.go`, and `offer_test.go`:
`tx.State().SetMigration`→`setMigration(tx.State(), …)`,
`tx.State().Migration`→`migration(tx.State(), …)`,
`rootState.Migration`→`migration(rootState, …)`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/sandbox/runtimemigration/... ./internal/sandbox/state/... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/runtimemigration internal/sandbox/state/root.go internal/sandbox/state/root_test.go
git commit -m "refactor(runtimemigration): own the migration registry accessors"
```

---

### Task 6: Project-trust accessors

**Files:**
- Create: `internal/projecttrust/approval_state.go`
- Create: `internal/projecttrust/approval_state_test.go`
- Modify: `internal/sandbox/state/project_trust.go` (types only)
- Modify: `internal/projecttrust/approval.go`
- Modify: `internal/sandbox/state/project_trust_test.go` (move the test)

**Interfaces:**
- Produces (unexported): `approvedProjectLayer(root *state.RootState, checkoutSlug string) (state.ApprovedProjectLayer, bool)`, `approveProjectLayer(root *state.RootState, checkoutSlug string, approval state.ApprovedProjectLayer)`
- Consumes: `state.RootState.ProjectTrust`, `state.ApprovedProjectLayer`, `state.TrustedInput`

- [ ] **Step 1: Move the failing test**

Move `TestApprovedProjectLayerRoundTripsPerCheckout` from
`state/project_trust_test.go` to `projecttrust/approval_state_test.go`. Seed the
root document through `state.WithRootState` (set `txn.State().AdoptedHomeVolumes`
directly through its exported field, or via `volume.ClaimAdoptedHomeVolume` once
Task 7 lands — use the exported field here), call `approveProjectLayer`, read
back with `state.ReadRootState` and `approvedProjectLayer`. Assert the other
checkout reads nothing and the other root field survives.

Add a no-deadlock test:

```go
func TestApproveProjectLayerRunsInsideAnOpenRootTransaction(t *testing.T) {
    // WithRootState(... approveProjectLayer(txn.State(), ...); txn.Commit())
    // must return without a lock error and the approval must read back.
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./internal/projecttrust/ -run TestApprovedProjectLayerRoundTripsPerCheckout -count=1`
Expected: FAIL/compile error, `undefined: approveProjectLayer`.

- [ ] **Step 3: Implement and update callers**

Create `approval_state.go` with the two pure functions. Remove the two methods
from `state/project_trust.go` (keep the types). In `approval.go`, replace
`root.ApprovedProjectLayer(slug)`→`approvedProjectLayer(root, slug)` and
`txn.State().ApproveProjectLayer(...)`→`approveProjectLayer(txn.State(), ...)`
at every call site.

- [ ] **Step 4: Run the test to verify it passes**

Run: `go test ./internal/projecttrust/... ./internal/sandbox/state/... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/projecttrust internal/sandbox/state/project_trust.go internal/sandbox/state/project_trust_test.go
git commit -m "refactor(projecttrust): own the project-trust state accessors"
```

---

### Task 7: Adoption-claim accessors and key format

**Files:**
- Create: `internal/sandbox/volume/adoption_claims.go`
- Create: `internal/sandbox/volume/adoption_claims_test.go`
- Modify: `internal/sandbox/state/root.go` (remove the three methods and `adoptedHomeVolumeKey`)
- Modify: `internal/sandbox/vm/adopt.go`, `internal/sandbox/vm/adopt_test.go`
- Modify: `internal/sandbox/volume/helpers_test.go`, `pruning` tests that call the old methods

**Interfaces:**
- Produces: `volume.AdoptionClaim{Slug, Agent, CheckoutSlug, Volume string}`, `volume.AdoptedHomeVolume(root *state.RootState, slug, agent string) (state.AdoptedHomeVolume, bool)`, `volume.ClaimAdoptedHomeVolume(root *state.RootState, slug, agent, checkoutSlug, volume string)`, `volume.ForgetAdoptedHomeVolume(root *state.RootState, checkoutSlug, volume string)`
- Consumes: `state.RootState.AdoptedHomeVolumes`, `state.AdoptedHomeVolume`

- [ ] **Step 1: Move the failing tests**

Move `TestRootStateAdoptedHomeVolumeRoundTrip` and
`TestRootStateForgetAdoptedHomeVolumeMatchesCheckoutAndVolume` from
`state/root_test.go` to `volume/adoption_claims_test.go`. Rewrite the seed with
`state.WithRootState` + `ClaimAdoptedHomeVolume(txn.State(), …)`, and reads with
`AdoptedHomeVolume(root, …)`. Add:

```go
func TestClaimAdoptedHomeVolumeIsIdempotentPerLegacyIdentity(t *testing.T) {
    // Claiming the same slug/agent twice leaves one entry, the second claim's values.
}
func TestClaimAdoptedHomeVolumeRunsInsideAnOpenRootTransaction(t *testing.T) {
    // WithRootState(... ClaimAdoptedHomeVolume(txn.State(), ...); txn.Commit())
    // must return without a lock error and the claim must read back.
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sandbox/volume/ -run 'TestRootStateAdopted|TestClaimAdopted' -count=1`
Expected: FAIL/compile error, `undefined: ClaimAdoptedHomeVolume`.

- [ ] **Step 3: Implement and update callers**

Create `adoption_claims.go` with the key helper and the three pure functions.
Remove the methods and `adoptedHomeVolumeKey` from `state/root.go`.

In `vm/adopt.go`, use `volume.AdoptedHomeVolume(txn.State(), …)`,
`volume.ClaimAdoptedHomeVolume(txn.State(), …)`, and
`volume.ForgetAdoptedHomeVolume` if used. Update `vm/adopt_test.go`,
`volume/helpers_test.go`, and the `pruning` tests that call
`txn.State().ClaimAdoptedHomeVolume`/`root.AdoptedHomeVolume` to the `volume`
API. Production `pruning` is not changed in this task.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/sandbox/vm/... ./internal/sandbox/volume/... ./internal/sandbox/pruning/... ./internal/sandbox/state/... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/volume internal/sandbox/vm internal/sandbox/state/root.go internal/sandbox/state/root_test.go internal/sandbox/pruning
git commit -m "refactor(volume): own the adoption-claim accessors and key format"
```

---

### Task 8: Pruning consumes typed adoption claims

**Files:**
- Modify: `internal/sandbox/volume/adoption_claims.go`
- Modify: `internal/sandbox/volume/adoption_claims_test.go`
- Modify: `internal/sandbox/pruning/candidates.go`, `purge.go`, `volumes.go`
- Modify: `internal/sandbox/pruning/candidates_test.go`, `purge_test.go`, `purge_flow_test.go`, `volumes_test.go`

**Interfaces:**
- Produces: `volume.AdoptionClaims(root *state.RootState) []volume.AdoptionClaim` (sorted by `Slug`, then `Agent`), `volume.RemoveAdoptionClaim(root *state.RootState, claim volume.AdoptionClaim) bool`
- Consumes: Task 7's `AdoptionClaim`

- [ ] **Step 1: Write the failing tests**

In `volume/adoption_claims_test.go` add:

```go
func TestAdoptionClaimsAreSortedAndCarryTheLegacyKey(t *testing.T) {
    // Two claims inserted out of order (b/pi, a/opencode); AdoptionClaims
    // returns a/opencode then b/pi with Slug/Agent/CheckoutSlug/Volume filled.
}
func TestRemoveAdoptionClaimRemovesOnlyTheNamedClaim(t *testing.T) {
    // Removing a/opencode leaves b/pi; removing an absent claim returns false.
}
```

In `pruning/purge_test.go` keep/add a scope test asserting an agent-scoped
purge matches only the claim whose key agent equals the scope agent, driven
through the typed claim.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sandbox/volume/ -run 'TestAdoptionClaims|TestRemoveAdoptionClaim' -count=1`
Expected: FAIL/compile error, `undefined: AdoptionClaims`.

- [ ] **Step 3: Implement and switch pruning**

Add `AdoptionClaims` (iterate the map, split the key into Slug/Agent, sort) and
`RemoveAdoptionClaim` (delete by reconstructed key, report whether present).

In `pruning/candidates.go`: change `enumerateVolumeCandidates` and
`enumerateAdoptionClaims` to take `[]volume.AdoptionClaim`; call
`volume.AdoptionClaims(root)`. In `pruning/volumes.go`: `volumeOwners` takes the
typed slice. In `pruning/purge.go`: `planVolumes` loops the typed slice;
`ownsClaim` reads `claim.Agent` instead of cutting the key; `planAdoptionClaims`
returns typed claims; `pruneSurvivingClaims` uses
`volume.AdoptedHomeVolume(root, claim.Slug, claim.Agent)` and
`volume.RemoveAdoptionClaim`. Delete the local `strings.Cut` key parsing.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/sandbox/pruning/... ./internal/sandbox/volume/... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/volume internal/sandbox/pruning
git commit -m "refactor(pruning): consume typed adoption claims"
```

---

### Task 9: Recovery-marker accessors

**Files:**
- Create: `internal/sandbox/volume/recovered_home_volume.go`
- Create: `internal/sandbox/volume/recovered_home_volume_test.go`
- Modify: `internal/sandbox/state/root.go` (remove `ClearAdoptedHomeVolume`)
- Modify: `internal/sandbox/state/root_test.go` (remove its four tests)
- Modify: `internal/sandbox/vm/adopt.go` (replace `persistRecoveredHomeVolume`), `internal/sandbox/vm/adopt_test.go`
- Modify: `internal/sandbox/volume/state.go:219`

**Interfaces:**
- Produces: `volume.RecordRecoveredHomeVolume(k state.Key, homeVolume string) error`, unexported `volume.clearAdoptedHomeVolume(checkoutSlug, volume string) error`
- Consumes: `state.RecoverHomeState`, `state.WithRootState`, `state.RootState.AdoptedHomeVolumes`, Task 7's `ForgetAdoptedHomeVolume`

- [ ] **Step 1: Move the failing tests**

Move `TestClearAdoptedHomeVolumeAbsentIsNoOp`,
`TestClearAdoptedHomeVolumeEmptyVolumeIsNoOp`,
`TestClearAdoptedHomeVolumeCommitError`, and
`TestClearAdoptedHomeVolumeEmptyVolumeSkipsLock` into
`volume/recovered_home_volume_test.go`; call `clearAdoptedHomeVolume`. For the
write-failure case use `state.OverrideStateWriteForTest(func(string, []byte) error { return wantErr })`.
For the corrupt-document/empty-volume case, write `{ corrupt: [\n` to
`filepath.Join(configpaths.Get().UserStateDir(), "state.yaml")` after creating
the root directory, and assert the call still returns nil.

Add:

```go
func TestRecordRecoveredHomeVolumeWritesOnlyANonEmptyVolume(t *testing.T) {
    // "" writes nothing (state stays missing); "vol-1" repairs/creates the key's
    // state with RecoveredHomeVolume set and HomeVolume untouched.
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sandbox/volume/ -run 'TestClearAdoptedHomeVolume|TestRecordRecoveredHomeVolume' -count=1`
Expected: FAIL/compile error, `undefined: clearAdoptedHomeVolume`.

- [ ] **Step 3: Implement and update callers**

Create `recovered_home_volume.go` with `RecordRecoveredHomeVolume` (move
`vm.persistRecoveredHomeVolume`, keeping the `""` no-op and the
`RecoverHomeState` repair) and `clearAdoptedHomeVolume` (move the body from
`state/root.go`, using `state.WithRootState` +
`ForgetAdoptedHomeVolume(txn.State(), …)`). Remove `ClearAdoptedHomeVolume`
from `state/root.go`.

In `vm/adopt.go`, delete `persistRecoveredHomeVolume` and call
`volume.RecordRecoveredHomeVolume`. In `volume/state.go`, call
`clearAdoptedHomeVolume(k.Slug, volume)`. Update the vm tests' direct call (if
any).

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/sandbox/volume/... ./internal/sandbox/vm/... ./internal/sandbox/state/... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/volume internal/sandbox/vm internal/sandbox/state/root.go internal/sandbox/state/root_test.go
git commit -m "refactor(volume): own the recovered-home-volume accessors"
```

---

### Task 10: Registry documentation, changelog, and final gate

**Files:**
- Modify: `.operator-shared/specs/state/state-model.md`
- Modify: `internal/sandbox/state/schema.go` (bump comment only)
- Create: `changelog.d/<slug>.changed.md`
- Modify: `.operator-shared/catalog.md` (plan entry)
- Modify: `.operator-shared/plans/2026-12-03-state-feature-registry-design.md` (status accepted)

**Interfaces:** none.

- [ ] **Step 1: Write the registry section**

In `specs/state/state-model.md`, add a **Feature-owned sections** section after
"Root document shape" with the spec's table (document field → wire type in
`state` → owning package → accessors, `pure`/`txn`) and the admission rule: a
new feature section is added only when its marker is genuinely launcher-global
or per-project, and its owner is added to this table. Add the **Retained core**
list (`env/secret/network/mount` fingerprints, `agent_version`/`agent_source`/
`docker_source`, `offered_versions`, `updates`).

Add one invariant bullet: "A feature section's accessors live with its owning
package; `state` owns only the schema and the transaction primitives." Point
`schema.go`'s bump comment at this section.

- [ ] **Step 2: Add the changelog fragment**

Predict the PR number per `changelog.d/README.md` (`gh api
'repos/{owner}/{repo}/issues?state=all&per_page=1' --jq '.[0].number + 1'`)
and write `changelog.d/<number>.changed.md`:

```
Per-feature persisted markers (learn session/decline, first run, resource and disk pressure, runtime migration, project trust, adoption recovery) are now read and recorded by their owning packages; `internal/sandbox/state` keeps the document schema and locked transactions. (#825)
```

- [ ] **Step 3: Update the brain**

Add this plan to the `plans/` section of `.operator-shared/catalog.md` with the
same style as the other entries; mark the design doc `Status: accepted`.

- [ ] **Step 4: Run the full gate**

Run: `make check`
Expected: every target prints `PASS` and the summary ends `check: <n> targets in <t>s`.

Run: `make compile-all`
Expected: all packages compile, including `msb`- and `integration`-tagged files.

- [ ] **Step 5: Commit**

```bash
git add .operator-shared/specs/state/state-model.md .operator-shared/catalog.md .operator-shared/plans/2026-12-03-state-feature-registry-design.md changelog.d internal/sandbox/state/schema.go
git commit -m "docs(state): document the feature-owned marker registry"
```

---

## Self-Review

- **Spec coverage:** Tasks 1–4 move the `HomeState` markers; 5–9 move the
  `RootState` markers and adoption registry; 10 writes the registry, retained
  core, changelog, and gate. The design's "Caller-facing surface", "Transaction
  shape", "Import edges", and "Registry" sections each map to at least one
  task.
- **Type consistency:** `AdoptionClaim` is defined in Task 7 and consumed in
  Task 8; `RecordRecoveredHomeVolume`/`clearAdoptedHomeVolume` are defined in
  Task 9; `ReadFirstRun` is exported in Task 3 and used by cmd there.
- **Review Focus:** deadlock (Tasks 5–7), empty-volume no-op (Task 9), schema
  stability (Task 10's `make check` plus the untouched pin tests), cmd/journeys
  (Task 1), agent-scoped purge (Task 8).
- **Proportion:** the plan names signatures and test cases, not bodies; the
  only code blocks are the new API signatures and two new tests.
