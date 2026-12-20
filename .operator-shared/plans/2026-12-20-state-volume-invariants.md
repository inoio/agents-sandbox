---
description: 'Design for issue #1297: state-owned destroy-region removal, in-place HomeState recovery that preserves fields it does not own, and one volume-ownership snapshot shared by prune, purge, candidates, and volume remove.'
read_if: 'Implementing #1297 or changing state lock ownership, RemoveHomeStateIf, recoveredHomeState, adoption-claim classification, or volume ownership/removal guards.'
---

# State/volume lock, recovery, and ownership invariants (#1297)

Date: 2026-12-20

## Status

Design, not yet implemented. Durable clauses fold into
[`specs/state/state-model.md`](../specs/state/state-model.md),
[`specs/volumes/home-volume-recovery.md`](../specs/volumes/home-volume-recovery.md), and
[`specs/volumes/runtime-management-commands.md`](../specs/volumes/runtime-management-commands.md)
when the work lands; this plan is deleted then.

## Intent

Three invariants live partly outside the package that owns them, so each caller
must remember the rule:

1. `state` exports `RemoveHomeStateIf` (self-locking) and
   `RemoveHomeStateIfUnderHomeLock` (for a caller already holding the lock).
   Choosing wrong deadlocks on the non-reentrant home lock. Purge's destroy
   phase picks the under-lock form because it holds every planned key's home
   lock across its sweep.
2. `volume.recoveredHomeState` rebuilds a `HomeState` by copying a fixed list
   of field names, and `commitHomeVolumePlan` assigns the result wholesale.
   `HomeState` fields added since — `LoginShell`, `ResourcePressure`,
   `DiskPressure`, `Learn` — are already silently dropped when recovery carries
   a readable prior forward.
3. Volume ownership rules are re-derived at four sites with three outcomes:
   `pruning/candidates.go` `volumeOwners` (state refs + adoption claims, skips
   malformed), `pruning/volumes.go` `PruneVolumes` (uses `volumeOwners`, so
   malformed claims own nothing), `pruning/purge.go`
   `classifyVolumeOwners` (in-scope/elsewhere, malformed fails closed), and
   `volume.RemoveVolumes` (state refs only — ignores adoption claims and
   malformed claims entirely).

## Goals

- Callers outside `state` cannot name or choose an under-lock state removal
  path; lock ownership stays inside `state`.
- Recovery mutates the prior `HomeState` in place and overwrites only the
  fields recovery owns; new fields survive by default.
- One implementation classifies volume ownership from state references,
  adoption claims, and malformed claims; prune candidates, volume prune, purge
  planning/execution, and `volume remove` all consume it.
- `volume remove` refuses a volume an adoption claim owns (including a
  malformed claim that names it) unless `--force`.
- Tests pin lock ordering/non-reentrancy, field survival, malformed claims, and
  ownership conflicts.

## Non-goals

- No on-disk `HomeState` or `RootState` schema change.
- No CLI flag, output-format, or confirmation-flow change; `volume remove`
  gains only the missing adoption-claim refusal its guard already claims to be.
- No new lock granularity or ordering; lock key paths and acquisition order are
  unchanged.
- No attempt to close `volume remove`'s confirm-then-remove race with
  concurrent writers (unchanged from today; purge already re-derives under the
  root lock).

## Anti-goals

- A caller that can still acquire the home lock twice or pick an unchecked
  lock variant.
- A recovery path whose allowed field set must be edited whenever `HomeState`
  grows.
- A volume-deletion guard that reads only state files while another owner
  record names the same volume.

## Constraints

- The home lock is a non-reentrant flock with a process-local held-path guard;
  the fixed lock order is root → per-key, home before project-VM. Purge's
  destroy phase deliberately holds the per-key locks across VM re-read,
  stale-state sweep, and VM destroy, then releases them before the root-locked
  volume phase.
- `state` cannot import `volume` (`volume` imports `state`);
  `pruning` already imports both. Ownership classification therefore belongs
  in `volume`, where `AdoptionClaim` and `RemoveVolumes` already live.
- Home-state removal reads the document under the home lock and removes it in
  the same lock hold; lock files live under `<root>/locks/` and are never
  removed.
- Adoption-claim writing was retired with identity adoption; claims are
  read-side records from older state. Their on-disk shape is fixed.

## Approaches and decisions

### 1. State removal under destroy locks

- **A (chosen): a destroy-region handle passed to `WithDestroyKeyLocks`'s
  callback.** The region is proof that its keys' home and project-VM locks are
  held; a method on it removes state without re-locking and rejects keys the
  region did not lock. `RemoveHomeStateIfUnderHomeLock` disappears. This keeps
  the sweep inside the same locked region as the VM re-read and destroy, so the
  refuse-before-delete guarantee is untouched.
- B: a `state`-owned batch removal that takes keys and locks internally. It
  cannot replace the purge's under-lock call without splitting the destroy
  region into two lock acquisitions, which loses "refusal deletes nothing" and
  reopens the home-lock/project-VM lock ordering window. Rejected.
- C: keep the exported under-lock function and rely on a doc comment or lint.
  Rejected: the API still invites the deadlock, and the contract test already
  has to carry it as an exception.

### 2. Recovery field preservation

- **A (chosen): mutate `cur` in place inside `RecoverHomeState`.** The callback
  overwrites only `HomeVolume`, `ImageDigest`, and clears
  `RecoveredHomeVolume`; every other field stays as read. A document with no
  usable prior is rebuilt fresh and fingerprinted. No field list exists to
  maintain.
- B: keep copying fields by name and add the missing ones. Rejected: the same
  bug recurs on the next `HomeState` field.
- C: reflection-based copy of all fields except owned ones. Rejected: hides
  the owned-field contract from a reader and still builds a detached copy; the
  in-place transaction the spec already mandates is simpler.

### 3. Ownership module

- **A (chosen): one `VolumeOwnership` snapshot plus a `Scope` type in
  `internal/sandbox/volume`.** It accounts for both state-reference fields,
  well-formed adoption claims, and malformed claims, and answers every query
  the four callers need (candidate attribution, keep/block decision, scope
  split, removal refusal). Purge re-derives the snapshot under the root lock
  through the same constructor.
- B: a small "does this one volume have an owner" helper called from each
  site, leaving scanning and scope logic per caller. Rejected: the malformed
  and scope rules still drift.
- C: put ownership in `state`. Rejected: creates an import cycle with
  `volume.AdoptionClaim` or duplicates claim parsing in `state`.

## Design

### 1. Destroy-region state removal (`internal/sandbox/state`)

Change the multi-key transaction primitive to hand the callback a region value
that proves the locks are held:

```go
// WithDestroyKeyLocks holds each key's blocking home lock and the project-VM
// lock taken through acquireVM, then runs fn with the region covering those
// keys. Lock order (slug, agent) and home-before-project-VM are unchanged.
func WithDestroyKeyLocks(
    keys []Key,
    acquireVM func(Key) (func(), error),
    fn func(*DestroyRegion) error,
) error

// RemoveHomeStateIf removes k's state under the region's already-held home
// lock, with the same predicate/missing/unreadable semantics as
// RemoveHomeStateIf. k must be one of the region's locked keys; any other key
// returns an error and removes nothing.
func (r *DestroyRegion) RemoveHomeStateIf(k Key, shouldRemove func(cur *HomeState) bool) error
```

- `DestroyRegion` is a state-owned type with unexported fields; callers cannot
  construct one. Its key set is the sorted, de-duplicated set the region
  acquired.
- `RemoveHomeStateIfUnderHomeLock` is deleted (and added to the forbidden
  export list in `api_contract_test.go`). The self-locking `RemoveHomeStateIf`
  stays for callers that hold no lock (`PruneStateArtifacts`,
  `PruneVolumes.removeStateForGoneKeys`, purge step 7).
- Shared read/decide/remove logic lives in one unexported helper taking a
  locked key; both exported entry points call it, the self-locking one after
  taking the home lock.
- `pruning.RemovalPlan.sweepStaleState(region)` calls
  `region.RemoveHomeStateIf(key, stateHasNoHomeVolume)` for its planned keys.
  The package-level `removeHomeStateIfLocked` seam is replaced by a
  region-shaped seam or by state fixtures, keeping the existing failure-path
  tests without exporting an under-lock path.
- A caller that mistakenly calls self-locking `RemoveHomeStateIf` on a key the
  region already holds hits the existing process-local held-path guard and
  fails fast with a descriptive error, not a deadlock.

### 2. In-place recovery (`internal/sandbox/volume`)

`commitHomeVolumePlan` stops building a whole replacement struct:

- Inside the `RecoverHomeState` callback, classify the prior:
  - **usable prior** — `exists && cur.RecoveredHomeVolume == ""`. Overwrite
    `cur.HomeVolume = plan.volume`, `cur.ImageDigest = info.Digest`, clear
    `cur.RecoveredHomeVolume`; leave every other field untouched. Do not call
    `fingerprints.Apply` (prior fingerprints describe the live VM and stay).
  - **rebuild** — missing/unparsable document, or a document carrying only the
    0.6–0.8 identity-adoption marker (`RecoveredHomeVolume != ""`). Reset `cur`
    to `state.NewHomeState(plan.volume, info.Digest)`, then
    `fingerprints.Apply` seeds the desired fingerprints.
  - Copy the resulting document into the returned `recoveredState` for the
    caller; never assign the callback's return over `cur`.
- If the transaction fails before the callback runs, `recoveredState` is the
  rebuild result (fresh state for `plan.volume` plus seeded fingerprints).
- `recoveredHomeState` and `priorOrNil` are replaced by one helper that mutates
  a `*state.HomeState` in place and reports the rebuilt state; the owned-field
  set (`home_volume`, `image_digest`, cleared `recovered_home_volume`) is
  documented once there and in `specs/state/state-model.md`.
- Recovery-owned fields are exactly those three; everything else — provenance,
  fingerprints, `OfferedVersions`, `LoginShell`, `ResourcePressure`,
  `DiskPressure`, `Learn`, and any field added later — survives a usable-prior
  recovery by default.

### 3. Volume ownership (`internal/sandbox/volume/ownership.go`)

One snapshot constructor set and query type:

```go
// Scope selects project artifacts by slug set and optional agent. An empty
// Agent matches every agent, including a legacy agent-less key.
type Scope struct {
    Slugs map[string]struct{}
    Agent string
}
func (s Scope) OwnsSlug(slug string) bool
func (s Scope) OwnsKey(k state.Key) bool
func (s Scope) OwnsClaim(c AdoptionClaim) bool

type OwnerKind int
const (
    OwnerState OwnerKind = iota
    OwnerAdoptionClaim
    OwnerMalformedClaim
)

// Owner is one recorded pointer to a home volume.
type Owner struct {
    Kind  OwnerKind
    Key   state.Key      // state key, or the claim's checkout key
    Claim AdoptionClaim  // zero unless an adoption-claim owner
}
func (o Owner) Label() string // "slug/agent" state key or claim identity, for warnings

type VolumeOwnership struct { /* unexported index volume -> []Owner */ }

// LoadVolumeOwnership reads project state references and root state and fails
// closed on an unreadable or corrupt document.
func LoadVolumeOwnership() (*VolumeOwnership, error)

// NewVolumeOwnership builds the snapshot from already-read inputs, for callers
// that re-derive ownership while holding the root lock.
func NewVolumeOwnership(references map[string][]state.Key, root *state.RootState) *VolumeOwnership

// OwnersOf returns every recorded owner of volume (state refs, well-formed
// claims, malformed claims), deterministically ordered.
func (o *VolumeOwnership) OwnersOf(volume string) []Owner

// AttributionKeys returns the project keys a volume is attributed to for
// candidate reporting: state keys that reference it plus each well-formed
// claim's checkout key. Malformed claims contribute no key.
func (o *VolumeOwnership) AttributionKeys(volume string) []state.Key

// SplitByScope partitions OwnersOf(volume) into owners the scope owns and
// owners it does not; malformed/empty-checkout claims are always elsewhere.
func (o *VolumeOwnership) SplitByScope(volume string, scope Scope) (owned, elsewhere []Owner)
```

Classification rules, in one place:

| Record | Names a volume | Owner key | Scope match | Deletion effect |
|---|---|---|---|---|
| State reference (`HomeVolume`, or `RecoveredHomeVolume` when `HomeVolume` empty) | that name | the state `Key` | `Scope.OwnsKey` | in-scope plans/removes; out-of-scope blocks |
| Adoption claim, registry key lacks `<slug>/<agent>` (malformed) | `claim.Volume` if non-empty | none | never in scope | always elsewhere: blocks deletion everywhere |
| Well-formed claim with empty `CheckoutSlug` | `claim.Volume` if non-empty | none | never in scope | always elsewhere (fail closed; replaces the old candidate fallback to the legacy slug) |
| Well-formed claim with empty `Volume` | nothing | — | — | ignored |
| Well-formed claim with `CheckoutSlug` and `Volume` | `claim.Volume` | `{CheckoutSlug, Agent}` | `Scope.OwnsClaim` (checkout slug in scope, agent match if scoped) | in-scope plans/removes; out-of-scope blocks |

A volume has one `Owner` per naming record; several owners of one volume are
kept (no early-out), so warnings list every owner and `elsewhere` always wins
over `owned` in deletion decisions.

Consumer wiring:

- **Candidates** (`pruning/candidates.go`): delete `volumeOwners`; a volume's
  candidate keys come from `AttributionKeys(name)` with the existing fallback
  to the name-parsed key when empty. `enumerateAdoptionClaims` uses the same
  well-formed/checkout rule (`CheckoutSlug != ""`, no legacy fallback), so a
  malformed or checkout-less claim credits no candidate.
- **Volume prune** (`pruning/volumes.go`): `PruneVolumes` loads
  `LoadVolumeOwnership`; a volume is kept when `OwnersOf(name)` is non-empty,
  warning with the owners' labels. This is the behavior fix for malformed
  claims: them being present now keeps the volume instead of looking orphaned.
- **Purge** (`pruning/purge.go`): `planVolumes` builds
  `NewVolumeOwnership(references, root)` and uses `SplitByScope`; a volume is
  planned when its name parses into the scope or it has an in-scope owner, and
  is refused with a warning when `elsewhere` is non-empty. In-scope owner keys
  feed `addKey`. `removeVolumes` builds a fresh snapshot under the root lock
  from `state.HomeVolumeReferences()` and `txn.State()` and re-applies the same
  `SplitByScope` check. `purgeScope` delegates slug/agent matching to
  `volume.Scope` instead of its own `ownsSlug`/`ownsKey`/`ownsClaim`. Malformed
  claims keep their current fail-closed refusal.
- **`volume remove`** (`volume/remove.go`): replace
  `refuseReferencedVolumes(names, references)` with a snapshot refusal that
  checks `OwnersOf(name)` for every requested name — state references,
  adoption claims, and malformed claims all refuse unless `--force`. The error
  names each blocking owner (referencing keys, claim checkout identities, or a
  malformed claim) and keeps the `--force` hint.

## Rollout

Three independent commits (or PRs), in any order; each compiles and tests on
its own:

1. `state`: destroy region, delete the under-lock export, update contract
   test and pruning sweep/test seams.
2. `volume`: in-place recovery and field-survival tests.
3. `volume` + `pruning`: ownership snapshot, migrate the four consumers,
   `volume remove` claim guard, docs and spec updates.

## Tests

- **State locking**: a self-locking removal attempted inside its own destroy
  region fails fast (held-path guard); `DestroyRegion.RemoveHomeStateIf` on a
  key outside the region errors and leaves state untouched; removal inside the
  region takes effect without re-locking and a concurrent locking writer waits
  until the region releases; predicate false/missing/unreadable semantics match
  the self-locking form; region releases all locks on callback or acquire
  failure. `api_contract_test.go` forbids the deleted export and raw writers.
- **Recovery**: a reflection-driven test populates every `HomeState` field
  with a non-zero sentinel, recovers from a usable prior, and asserts only
  `HomeVolume`, `ImageDigest`, and `RecoveredHomeVolume` differ — any future
  field is covered without editing the test, and its sentinel filling proves it
  survived. Usable prior keeps fingerprints and provenance (including
  `LoginShell`, `ResourcePressure`, `DiskPressure`, `Learn`); the identity
  adoption marker rebuilds and seeds desired fingerprints; missing/corrupt
  rebuilds and seeds fingerprints; callback-not-run fallback returns a fresh
  fingerprinted state.
- **Ownership**: table tests over the classification matrix above, including
  state `RecoveredHomeVolume` references, multiple state keys/claim conflicts,
  in-scope plus out-of-scope owners (`elsewhere` wins), malformed claims with
  and without a volume, empty `CheckoutSlug`, empty `Volume`, and duplicate
  attribution keys. Consumer tests: volume prune keeps a malformed-claimed
  volume and warns; candidates attribute a claim to its checkout key and skip
  malformed/checkout-less claims; purge plans/refuses by Scope and re-derives
  under the root lock; `volume remove` refuses claim-named volumes without
  `--force`, names the owner, and removes with `--force`.

## Docs to update

- `specs/state/state-model.md`: exported mutation API list (replace the
  under-lock entry with the destroy-region method), recovery section rewritten
  around owned-vs-preserved fields.
- `specs/volumes/home-volume-recovery.md`: recovery preserves unowned fields,
  owned-field set, identity-adoption-marker rebuild.
- `specs/volumes/runtime-management-commands.md` and `docs/commands.md`
  (`volume remove`): reference guard covers adoption claims and malformed
  claims, not only project state files.
- Changelog fragment for the PRs.

## Acceptance mapping

| Criterion | Where |
|---|---|
| No external under-lock removal path; purge sweep uses a state-owned API | Destroy region; deleted export; contract test |
| Recovery preserves all prior fields except owned ones, with a new-field test | In-place callback; reflection sentinel test |
| One ownership implementation across prune/purge/candidates/volume remove; `volume remove` respects claims unless `--force` | `VolumeOwnership` + `Scope`; four consumers rewired |
| Tests for lock ordering/non-reentrancy, malformed claims, ownership conflicts | State, recovery, ownership test suites above |
