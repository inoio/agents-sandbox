# Feature-owned state markers

Issue: [#825](https://github.com/inoio/agents-sandbox/issues/825)
Status: accepted
Date: 2026-12-03

## Intent

`internal/sandbox/state` is the persistence core: document schema, locked
transactions, locks, and atomic writes. It has also accumulated a per-feature
registry — learn session and decline, first run, resource and disk pressure,
runtime migration, project trust, adopted-home recovery — each with its own
`Read*`/`Record*`/`Mark*`/`Clear*` functions. Every new feature adds another
section and another set of accessors to the same package, so `state` reads as a
registry of unrelated subsystems rather than one cohesive module.

This change makes the ownership boundary explicit: `state` keeps the document
schema and the locked-transaction core; each feature's marker policy and
accessors live in the package that owns the feature. The sections that must
remain in the shared document become a documented registry rather than
open-ended growth.

## Current shape

Two documents hold the markers:

- `HomeState` (`<root>/<slug>/<agent>/state.yaml`):
  `recovered_home_volume`, `resource_pressure`, `disk_pressure`, `learn`.
- `RootState` (`<root>/state.yaml`):
  `migrations`, `adopted_home_volumes`, `project_trust`, `learn_declines`,
  `first_runs`.

`updates` (launcher/agent update checks) is out of scope: it has its own
contract in `specs/state/upgrade-state.md`.

## The constraint that shapes the answer

`state` is a leaf: every owning package already imports it, and `state` imports
none of them. A feature's wire type is a field of `HomeState`/`RootState`, so
relocating that type into its owner would make `state` import the owner — an
import cycle.

Therefore "move the marker next to its owner" can mean the marker's **policy and
accessors**, not its YAML type. The type and field stay in `state` as the
document schema. The alternative that relocates the type (an opaque
`yaml.Node`/extension section decoded by the owner) is recorded as rejected
below.

## Decision

**Keep the schema in `state`; move each feature's accessors and policy to its
owning package.** The boundary rule:

- `state` owns document types and fields, schema versions, lock and transaction
  primitives (`WithHomeState`, `RecoverHomeState`, `WithRootState`,
  `WithKeyLocks`), path helpers, and the cross-cutting config fingerprints.
- An owning package owns the read/record/mark/clear functions for its section,
  written against the exported document fields through the transaction
  primitives. Those functions keep their existing guards and comments —
  skip-when-missing-state, compare-and-set on the observed hit, idempotency,
  best-effort warnings — unchanged in behavior.
- A new feature adds a section to a shared document only when its marker is
  genuinely launcher-global or per-project, and its owner is added to the
  registry table in `specs/state/state-model.md`.

No schema version bump and no data migration: the YAML shape is unchanged.

### Moves

"Shape" says whether the moved accessor runs its own locked transaction (`txn`)
or is a pure function over the document because its caller already holds the
lock (`pure`). A `pure` accessor must never open a transaction: flock is not
reentrant, so a self-contained wrapper called inside an open `WithRootState`
closure self-deadlocks.

| Document field | Wire type (stays in `state`) | Owner | Accessors moved (shape) |
|---|---|---|---|
| `home.recovered_home_volume` | `HomeState.RecoveredHomeVolume` | `internal/sandbox/volume` | `vm.persistRecoveredHomeVolume` → `volume.RecordRecoveredHomeVolume` (`txn`, repair semantics) |
| `home.resource_pressure` | `ResourcePressureState` | `internal/sandbox/resourceproposal` | unexported `recordResourcePressure`, `markResourcePressureOffered` (`txn`), reached through the `...BestEffort` wrappers |
| `home.disk_pressure` | `DiskPressureState` | `internal/sandbox/resourceproposal` | unexported `recordDiskPressure`, `markDiskPressureOffered`, `clearDiskPressure` (`txn`), reached through the `...BestEffort` wrappers |
| `home.learn` | `LearnSession`, `LearnManifestEntry` | `internal/sandbox/learn` | `learn.RecordSession` (`txn`), `learn.ReadSession` (snapshot read), `learn.ClearSession` (`txn`) |
| `root.migrations` | `Migration`, `MigrationStatus` | `internal/sandbox/runtimemigration` | unexported `migration`, `setMigration` (`pure`) |
| `root.adopted_home_volumes` | `AdoptedHomeVolume` | `internal/sandbox/volume` | `volume.AdoptedHomeVolume`, `volume.ClaimAdoptedHomeVolume` (`pure`); unexported `forgetAdoptedHomeVolume` (`pure`), `clearAdoptedHomeVolume` (`txn`) |
| `root.project_trust` | `ApprovedProjectLayer`, `TrustedInput` | `internal/projecttrust` | unexported `approvedProjectLayer`, `approveProjectLayer` (`pure`) |
| `root.learn_declines` | `LearnDecline` | `internal/sandbox/analyser` | unexported `recordLearnDecline`, `learnDeclined` (`txn`) |
| `root.first_runs` | `FirstRunRecord`, `FirstRunChoice` | `internal/firstrun` | `firstrun.ReadFirstRun` (`txn`); unexported `recordFirstRun` (`txn`) |

### Caller-facing surface

Accessors become unexported when only their owner calls them. The exceptions,
and the callers that force them:

- `learn.ReadSession`, `learn.ClearSession` — `cmd/agents-sandbox/commands_config.go`
  binds them as the `config learn` seams.
- `learn.RecordSession` — `test/msb/journeys/steps_learn.go` (msb-tagged harness
  code, not a `_test.go` file) seeds a recorded session. The owner and its tests
  also use it.
- `firstrun.ReadFirstRun` — `cmd/agents-sandbox/commands_cli_test.go` asserts the
  recorded first-run outcome after a CLI run. Exporting the read keeps the test
  off the raw schema; the record side stays unexported.
- `volume.AdoptedHomeVolume`, `volume.ClaimAdoptedHomeVolume`,
  `volume.RecordRecoveredHomeVolume` — `vm` reads/writes them.
- `volume.AdoptionClaims`, `volume.RemoveAdoptionClaim` (new, see below) —
  `pruning` enumerates and retires claims.

Everything else is owner-private (`analyser.recordLearnDecline`/
`learnDeclined`, `firstrun.recordFirstRun`,
`resourceproposal.recordDiskPressure`, `runtimemigration.migration`/
`setMigration`, `projecttrust.approvedProjectLayer`/`approveProjectLayer`,
`volume.clearAdoptedHomeVolume`/`forgetAdoptedHomeVolume`). The wire types stay
exported from `state`, because they are the schema.

`cmd` tests that seed or read learn state switch to the `learn` exports;
`test/msb/journeys` switches to `learn.RecordSession`/`learn.ReadSession`.

### The adoption-claim registry

`pruning` does not just read a claim: production code iterates
`RootState.AdoptedHomeVolumes`, parses the legacy `"<slug>/<agent>"` key to
apply an agent scope, enumerates claims as volume owners, and deletes entries.
Leaving that raw map access in `pruning` would leave the persisted key format
owned by a consumer, not by `volume`.

`volume` therefore owns the claim registry's key format and exposes:

- `type AdoptionClaim struct { Slug, Agent, CheckoutSlug, Volume string }`
  (the legacy identity key plus the checkout and volume that own it).
- `AdoptionClaims(root *state.RootState) []AdoptionClaim` — enumerates, sorted
  for deterministic reports.
- `AdoptedHomeVolume(root *state.RootState, slug, agent string) (state.AdoptedHomeVolume, bool)`
- `ClaimAdoptedHomeVolume(root *state.RootState, slug, agent, checkoutSlug, volume string)`
- `RemoveAdoptionClaim(root *state.RootState, claim AdoptionClaim) bool`

`volume` also owns the two internal writes: unexported `forgetAdoptedHomeVolume(root *state.RootState, checkoutSlug, volume string)` (pure) and `clearAdoptedHomeVolume(checkoutSlug, volume string) error` (transactional).

`pruning`'s `planVolumes`, `planAdoptionClaims`, `ownsClaim`,
`pruneSurvivingClaims`, `candidates.go`, and `volumes.go` switch to the typed
claim and stop cutting the key string themselves. The unexported key
constructor/parser move into `volume`.

### Retained core

These are deliberately not in the registry: they are lifecycle/core facts, not
per-feature markers, and their policy is already owned outside `state` or is
cross-cutting.

- Config fingerprints (`env_state`, `secret_state`, `network_state`,
  `mount_state`) — reconfig decision core.
- `agent_version`, `agent_source`, `docker_source` — runner-image provenance,
  written by `prepare`/`cmd`, read during recovery and upgrade.
- `offered_versions` (`HomeState.Offered`/`MarkOffered`) — the image-rebuild
  prompt marker, owned by `prepare`'s upgrade flow.
- `updates` (`launcher`, `agents`) — update-check state with its own contract in
  `specs/state/upgrade-state.md`.

### Import edges

`vm` and `pruning` gain a production import of `volume`. This is acyclic:
`volume` does not import `vm`, `pruning`, `prepare`, or `session` (verified with
`go list -deps`). `cmd/agents-sandbox` and `test/msb/journeys` gain an import of
`learn` where they used the `state` accessors. No other new package edge is
introduced; every other owner already imports `state`.

### Registry

`specs/state/state-model.md` gains a **Feature-owned sections** section with the
table above (field → owner → accessors) and the admission rule. Its invariants
gain one line: a new feature section is registered there, and its accessors live
with the owner, not in `state`. `state/schema.go`'s bump comment points at the
registry so a schema bump and a registry update happen together.

The remaining feature sections are the "explicit, documented registry surface"
the issue allows; the registry is the answer to "would a new feature's persisted
flag plausibly belong somewhere other than `state`?" — the field may still be in
the shared document, but the behavior does not.

## Rejected alternatives

- **Opaque extension sections.** Store each feature as a `yaml.Node`/raw blob in
  the document, with the owner defining its type and codec. This fully relocates
  the marker and stops `state` growing fields, but requires a schema bump and a
  migration of every existing section, and gives up the schema pin test's
  coverage of feature shapes. Rejected for a refactor whose goal is ownership,
  not a document redesign.
- **Registry only.** Leave every function in `state` and add documentation. This
  is the smallest change but leaves the exported surface — the actual symptom —
  untouched.
- **Per-feature documents/files.** Give each marker its own file and lock. This
  contradicts the one-document invariant in `specs/state/state-model.md` and
  multiplies lock management for no user-visible gain.

## Testing

- Move each feature's unit tests to the owner package, named after the unit
  (`learn/session_state_test.go`, `resourceproposal/pressure_state_test.go`, …).
  They keep testing the same behaviors and guards.
- Keep in `state` the tests that exercise the schema and transaction core:
  YAML round-trips and wire-key pins for the types, schema-version rejection,
  lock behavior, and `WriteInstalled`.
- Add a small owner test that the moved accessor still refuses to create a
  fingerprint-less state (the existing skip-if-missing cases), since that
  invariant now lives outside `state`.
- Update `pruning`'s adoption tests to build claims through the `volume` API, so
  the persisted key format is exercised in one place. Keep a pruning test that
  an agent-scoped purge still matches the claim's agent and a checkout-scoped
  purge still leaves another checkout's claim.
- Update `cmd/agents-sandbox` (the `config learn` seams and the state-seeding
  tests) and `test/msb/journeys` (the learn steps) to the `learn` exports.
- `make check` before finalizing; `make lint` after the moves.

## Acceptance criteria mapping

- *Feature-specific markers live with their owning subsystem, or the remaining
  ones are an explicit, documented registry surface.* Accessors move; sections
  are documented in the registry.
- *The transaction/schema core is unchanged in behavior.* Only function
  locations change; transaction primitives and document shapes are untouched.
- *No schema version bump beyond what the move requires.* No bump: the YAML is
  unchanged.

## Risks

- Document fields stay exported, so a package can still mutate them directly
  inside a transaction. That is already true today; the transaction primitive
  remains the only write path, and the registry names the expected owner.
- The move touches seven owners plus `cmd/agents-sandbox`,
  `test/msb/journeys`, and production `pruning`. Wide but mechanical; the
  compiler and the existing tests are the safety net.
- The typed adoption-claim API is the one place scope is larger than a pure
  function move: `pruning` stops reading the raw map and key format. That is
  deliberate — otherwise the persisted claim format stays owned by a consumer —
  and is covered by the existing purge/candidate tests.
- A future feature could still add an unregistered section. The schema pin test
  forces a schema bump on any field change; the bump comment and the registry
  rule make the ownership update part of that edit.

## Left to the builder

- Exact file names inside each owner package.
- Whether to add a reflection test that pins the registry's field set; the
  design prefers the documentation rule plus the existing schema pin, and a
  cheap test is acceptable if it does not ossify unrelated struct layout.
- Whether `volume.AdoptionClaim` is a struct with embedded
  `state.AdoptedHomeVolume` or names its fields explicitly; either keeps the key
  format inside `volume`.
