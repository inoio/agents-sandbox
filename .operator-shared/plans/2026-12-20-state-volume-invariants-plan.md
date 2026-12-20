---
description: 'Implementation plan for #1297: destroy-region state removal, in-place HomeState recovery, and the shared volume-ownership snapshot.'
read_if: 'Executing the #1297 state/volume invariants plan task-by-task; changing DestroyRegion, HomeState recovery carry-forward, or VolumeOwnership wiring.'
---

# State/Volume Lock, Recovery, and Ownership Invariants Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move the under-lock state removal, recovery field preservation, and volume-ownership classification behind one owner each.

**Architecture:** State exposes a lock-holding `DestroyRegion` value; `volume` mutates a prior `HomeState` in place during recovery; `volume.VolumeOwnership` classifies state references, adoption claims, and malformed claims for every deletion path.

**Tech Stack:** Go 1.27, Go tests (`-tags microsandbox_ffi_path`), golangci-lint.

**Spec:** [state-volume-invariants design](2026-12-20-state-volume-invariants.md)

## Global Constraints

- No on-disk `HomeState`/`RootState` schema change; no CLI flag/output/confirmation change.
- Lock key paths and acquisition order (root → per-key, home before project-VM) unchanged.
- `state` must not import `volume`; `volume` may import `state`; `pruning` imports both.
- Use `make fmt`/`make lint`, never `go fmt`/`go vet`. Test naming: `state_test.go` for recovery, `ownership_test.go` for ownership.
- `volume remove` now refuses adoption-claim-owned volumes unless `--force`; error keeps the `--force` hint and names each owner.

## Review Focus

- A self-locking `RemoveHomeStateIf` called while the same destroy region holds the key must fail fast, never deadlock.
- `DestroyRegion.RemoveHomeStateIf` on a key the region did not lock must error and remove nothing.
- A new `HomeState` field must survive usable-prior recovery without editing the recovery code or its test.
- A malformed or checkout-less adoption claim must block pruning/purge/`volume remove` and credit no candidate, including when it shares a volume with an in-scope state reference or another owner.
- `volume remove --force` still removes a claim-owned volume; without force the error names the state key or claim owner.

## File Structure

- `internal/sandbox/state/lockkeys.go`: `DestroyRegion`, updated `WithDestroyKeyLocks`.
- `internal/sandbox/state/state.go`: shared locked removal helper; delete under-lock export.
- `internal/sandbox/volume/state.go`: in-place recovery helper.
- `internal/sandbox/volume/ownership.go` (new): `Scope`, `Owner`, `VolumeOwnership`.
- `internal/sandbox/volume/remove.go`: ownership-based removal guard.
- `internal/sandbox/pruning/{purge,state_sweep,candidates,volumes}.go`: consume the two APIs above.

---

### Task 1: DestroyRegion state removal API

**Files:**
- Modify: `internal/sandbox/state/lockkeys.go`, `internal/sandbox/state/state.go`, `internal/sandbox/state/api_contract_test.go`, `internal/sandbox/state/lockkeys_test.go`, `internal/sandbox/state/state_test.go`

**Interfaces:**
- Produces:
  - `func WithDestroyKeyLocks(keys []Key, acquireVM func(Key) (func(), error), fn func(*DestroyRegion) error) error`
  - `type DestroyRegion struct { held map[Key]struct{} }` (unexported fields)
  - `func (r *DestroyRegion) RemoveHomeStateIf(k Key, shouldRemove func(cur *HomeState) bool) error`
- Deletes: `RemoveHomeStateIfUnderHomeLock`.

- [ ] **Step 1: Write failing tests in `lockkeys_test.go`**

Update all existing `WithDestroyKeyLocks` callbacks to `func(*DestroyRegion) error`. Add:

```go
func TestDestroyRegionRemoveHomeStateIfRemovesUnderHeldLocks(t *testing.T)
func TestDestroyRegionRemoveHomeStateIfRejectsUnheldKey(t *testing.T) // state left intact
func TestDestroyRegionRemoveHomeStateIfSelfLockFailsFast(t *testing.T) // calling RemoveHomeStateIf inside the region errors, not deadlocks
```

Seed state through `WithHomeState`; for the unheld-key case assert the error and that `ReadState` still returns the document.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/state -run 'TestDestroyRegion|TestWithDestroyKeyLocks' -v`
Expected: compile failure (`DestroyRegion` undefined).

- [ ] **Step 3: Implement**

In `lockkeys.go`, change `fn` to `func(*DestroyRegion) error`; populate `held` with each acquired key; pass `&DestroyRegion{held: held}` to `fn`.
In `state.go`, move the body of `RemoveHomeStateIfUnderHomeLock` into unexported `removeHomeStateIfLocked(k, shouldRemove)` and have self-locking `RemoveHomeStateIf` call it under `withHomeLock`. `DestroyRegion.RemoveHomeStateIf` returns an error naming the key when absent from `r.held`, else calls `removeHomeStateIfLocked`.
Delete `RemoveHomeStateIfUnderHomeLock`; add it to the `forbidden` map in `api_contract_test.go` and remove the exception from its doc comment.

- [ ] **Step 4: Run tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/state`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/state
git commit -m "state: replace under-lock state removal with DestroyRegion"
```

---

### Task 2: Purge sweep uses DestroyRegion

**Files:**
- Modify: `internal/sandbox/pruning/purge.go`, `internal/sandbox/pruning/purge_test.go`

**Interfaces:**
- Consumes: Task 1 `WithDestroyKeyLocks`, `(*state.DestroyRegion).RemoveHomeStateIf`.
- Produces: `func (p *RemovalPlan) sweepStaleState(region *state.DestroyRegion) error`; package seam `var removeHomeStateInRegion = func(region *state.DestroyRegion, k state.Key, shouldRemove func(*state.HomeState) bool) error { return region.RemoveHomeStateIf(k, shouldRemove) }`.

- [ ] **Step 1: Update purge and tests**

Change `beginProjectVMDestroy`'s callback to `func(region *state.DestroyRegion) error` and pass `region` to `sweepStaleState`. Replace `removeHomeStateIfLocked` uses with `removeHomeStateInRegion(region, key, stateHasNoHomeVolume)`. Remove the `removeHomeStateIfLocked` var.
Update `purge_test.go` stubs/tests that named `removeHomeStateIfLocked` to stub `removeHomeStateInRegion` with matching signature, keeping their assertions.

- [ ] **Step 2: Run tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/pruning`
Expected: PASS.

- [ ] **Step 3: Commit**

```bash
git add internal/sandbox/pruning
git commit -m "pruning: sweep stale state through the destroy region"
```

---

### Task 3: In-place recovery preserves unowned HomeState fields

**Files:**
- Modify: `internal/sandbox/volume/state.go`, `internal/sandbox/volume/state_test.go`

**Interfaces:**
- Produces:
  - `func applyRecoveredHomeState(cur *state.HomeState, recoveredVolume, digest string, rebuild bool, fingerprints state.Fingerprints) state.HomeState`
  - Owned fields when `rebuild == false`: set `cur.HomeVolume`, `cur.ImageDigest`, clear `cur.RecoveredHomeVolume`; return `*cur`. When `rebuild == true`: reset `*cur` to `state.NewHomeState(recoveredVolume, digest)`, apply `fingerprints`, return `*cur`.
- Deletes: `recoveredHomeState`, `priorOrNil`.

- [ ] **Step 1: Write failing tests in `state_test.go`**

```go
func TestRecoverHomeStatePreservesEveryUnownedField(t *testing.T)
func TestResolveHomeVolume_RecoveryPreservesUnownedFields(t *testing.T)
```

The first fills every exported `state.HomeState` field with a non-zero sentinel via reflection (fail on unsupported kinds), runs `applyRecoveredHomeState(cur, recoveredVolume, digest, false, fingerprints)`, and asserts every field except `HomeVolume`, `ImageDigest`, `RecoveredHomeVolume` is `reflect.DeepEqual` to its pre-call value. The second drives `ResolveHomeVolume` through recorded-volume-gone recovery with `LoginShell`, `ResourcePressure`, `DiskPressure`, and `Learn` populated and asserts they survive in the persisted state.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/volume -run 'TestRecoverHomeStatePreservesEveryUnownedField|TestResolveHomeVolume_RecoveryPreservesUnownedFields' -v`
Expected: FAIL (helper missing / fields dropped).

- [ ] **Step 3: Implement**

In `commitHomeVolumePlan`, inside the `RecoverHomeState` callback compute `rebuild := !exists || cur.RecoveredHomeVolume != ""` and set `recoveredState = applyRecoveredHomeState(cur, plan.volume, info.Digest, rebuild, fingerprints)`. Replace the callback-not-run fallback with `recoveredState = applyRecoveredHomeState(new(state.HomeState), plan.volume, info.Digest, true, fingerprints)`. Implement `applyRecoveredHomeState` per the Interfaces block and delete the two replaced helpers.

- [ ] **Step 4: Run tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/volume`
Expected: PASS (existing repair/carry-forward tests unchanged).

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/volume/state.go internal/sandbox/volume/state_test.go
git commit -m "volume: preserve unowned HomeState fields on recovery"
```

---

### Task 4: Volume ownership snapshot and Scope

**Files:**
- Create: `internal/sandbox/volume/ownership.go`, `internal/sandbox/volume/ownership_test.go`

**Interfaces:**
- Produces: `Scope{Slugs map[string]struct{}; Agent string}` with `OwnsSlug`, `OwnsKey`, `OwnsClaim`; `OwnerKind` (`OwnerState`, `OwnerAdoptionClaim`, `OwnerMalformedClaim`); `Owner{Kind, Key, Claim}` with `Label() string`; `VolumeOwnership` with `LoadVolumeOwnership() (*VolumeOwnership, error)`, `NewVolumeOwnership(references map[string][]state.Key, root *state.RootState) *VolumeOwnership`, `OwnersOf(volume string) []Owner`, `AttributionKeys(volume string) []state.Key`, `SplitByScope(volume string, scope Scope) (owned, elsewhere []Owner)`.

- [ ] **Step 1: Write failing tests in `ownership_test.go`**

Table-driven `TestVolumeOwnershipClassifiesOwners` covering: state ref; pending `RecoveredHomeVolume` via `LoadVolumeOwnership`; well-formed claim → owner key `{CheckoutSlug, Agent}` and `OwnsClaim` scope match; malformed key; empty `CheckoutSlug`; empty `Volume`; state key + claim conflict on one volume; in-scope + elsewhere conflict (`elsewhere` contains the outside owner); `Label()` for each kind; deterministic owner order. `TestScopeOwnership` covers slug/agent/legacy empty-agent matching.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/volume -run 'TestVolumeOwnership|TestScopeOwnership' -v`
Expected: compile failure (symbols undefined).

- [ ] **Step 3: Implement `ownership.go`**

- `LoadVolumeOwnership` calls `state.HomeVolumeReferences()` and `state.ReadRootState()`, propagating errors (fail closed).
- `NewVolumeOwnership` indexes `references` as `OwnerState` owners and `AdoptionClaims(root)` as `OwnerAdoptionClaim` when well-formed with non-empty `CheckoutSlug` and `Volume`; key lacking `/` or empty `CheckoutSlug` (with non-empty `Volume`) becomes `OwnerMalformedClaim` with no attribution key. Empty `Volume` is ignored.
- `OwnersOf` returns all owners sorted by kind then key/label; `AttributionKeys` returns state keys plus `{CheckoutSlug, Agent}` from well-formed claims, deduped and sorted; `SplitByScope` partitions using `OwnsKey`/`OwnsClaim`, always placing malformed/checkout-less claims in `elsewhere`.

- [ ] **Step 4: Run tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/volume`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/volume/ownership.go internal/sandbox/volume/ownership_test.go
git commit -m "volume: add shared volume ownership snapshot"
```

---

### Task 5: Rewire prune candidates, volume prune, and purge

**Files:**
- Modify: `internal/sandbox/pruning/candidates.go`, `internal/sandbox/pruning/volumes.go`, `internal/sandbox/pruning/purge.go`; tests `candidates_test.go`, `volumes_test.go`, `purge_test.go`

**Interfaces:**
- Consumes: Task 4 `LoadVolumeOwnership`, `NewVolumeOwnership`, `OwnersOf`, `AttributionKeys`, `SplitByScope`, `Scope`, `Owner.Label`.

- [ ] **Step 1: Migrate callers and add failing tests**

- `candidates.go`: delete `volumeOwners`; `enumerateVolumeCandidates` calls `AttributionKeys(name)` and falls back to the name-parsed key when empty; `enumerateAdoptionClaims` skips malformed claims and claims with empty `CheckoutSlug` (drop the legacy-slug fallback).
- `volumes.go`: `PruneVolumes` loads `LoadVolumeOwnership`; `pruneHomeVolumes` takes `*volume.VolumeOwnership` and keeps a volume when `len(OwnersOf(name)) > 0`, warning with owner labels.
- `purge.go`: `purgeScope` delegates `ownsSlug`/`ownsKey`/`ownsClaim` to `volume.Scope`. `planVolumes` builds `NewVolumeOwnership(references, root)` and uses `SplitByScope` (elsewhere blocks with warning; in-scope owner keys feed `addKey`). `removeVolumes` re-builds the snapshot under the root lock from fresh `state.HomeVolumeReferences()` and `txn.State()` and re-checks `SplitByScope`.

Add tests:

```go
func TestPruneVolumesKeepsMalformedClaimVolume(t *testing.T) // volume named by malformed claim survives with warning
func TestCandidatesSkipCheckoutlessAndMalformedClaims(t *testing.T)
func TestPurgeRefusesOutsideOwnerOfSameVolume(t *testing.T) // state ref + outside claim: elsewhere wins
```

Update existing tests that referenced `volumeOwners` or its fallback behavior.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/pruning`
Expected: FAIL on the new malformed-claim/checkout-less/conflict cases before the wiring lands.

- [ ] **Step 3: Implement the three migrations, then run tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/pruning`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/sandbox/pruning
git commit -m "pruning: use shared volume ownership for prune and purge"
```

---

### Task 6: `volume remove` claim guard, docs, and spec fold

**Files:**
- Modify: `internal/sandbox/volume/remove.go`, `internal/sandbox/volume/remove_test.go`, `docs/commands.md`, `.operator-shared/specs/state/state-model.md`, `.operator-shared/specs/volumes/home-volume-recovery.md`, `.operator-shared/specs/volumes/runtime-management-commands.md`

**Interfaces:**
- Consumes: Task 4 `LoadVolumeOwnership`, `OwnersOf`, `Owner.Label`.

- [ ] **Step 1: Write failing tests in `remove_test.go`**

```go
func TestRemoveVolumesRefusesAdoptionClaim(t *testing.T) // soft claim ownership refuses, error names checkout identity
func TestRemoveVolumesForceBypassesAdoptionClaim(t *testing.T)
func TestRemoveVolumesRefusesMalformedClaim(t *testing.T) // error names malformed claim; nothing removed
```

Seed root state with `state.WithRootState` (`AdoptedHomeVolumes` entry; malformed key e.g. `"no-separator"`).

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/volume -run 'TestRemoveVolumes.*Claim' -v`
Expected: FAIL (claim-owned volume currently removed).

- [ ] **Step 3: Implement guard**

In `RemoveVolumes`, when `!force`, call `LoadVolumeOwnership`; replace `refuseReferencedVolumes` with a check over `OwnersOf(name)` for each requested name, formatting each owner (state keys as `slug/agent`, claims by checkout identity, malformed claims marked malformed) and returning the existing `refusing to remove volume(s)... re-run with --force` error shape. Update `docs/commands.md` (`volume remove` section) to state the guard covers state references and adoption claims.

- [ ] **Step 4: Fold durable clauses and run gates**

Fold into `specs/state/state-model.md` (destroy-region API and recovery owned-vs-preserved fields), `specs/volumes/home-volume-recovery.md` (unowned fields preserved), `specs/volumes/runtime-management-commands.md` (`volume remove` claim guard). Delete both `2026-12-20-state-volume-invariants*.md` plan files and their catalog entries once folded.

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/volume ./internal/sandbox/pruning ./internal/sandbox/state && make check`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/volume/remove.go internal/sandbox/volume/remove_test.go docs/commands.md .operator-shared
git commit -m "volume: refuse claim-owned volumes on remove and fold specs"
```
