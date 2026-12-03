---
description: Design for #826 - extracting the detached-job recipe (marker identity, stale kill, readiness await) and its dockerd/agent-serve adapters from internal/sandbox/vm into a leaf package internal/sandbox/detached, with the guest account constants moving to internal/sandbox/guest. Records the seam decision and the no-behavior-change boundary.
read_if: Implementing #826; moving the detached-job recipe or its dockerd/agent-daemon adapters; touching detachedService, ensureDetachedService, killJobs, awaitJobReady, startDockerdIfPresent, ensureDaemon, the detached marker identity, or the guest account constants; or deciding where new runtime-owned background-service code belongs.
---

# Detached-job extraction (#826)

## Intent

`internal/sandbox/vm` is the largest package and mixes the VM lifecycle with a
self-contained mechanism: launch a marked runtime-owned detached job, probe its
readiness, kill a stale instance by changed arguments, and keep a service
running. `detached.go`/`detached_service.go` implement that recipe;
`dockerd.go`/`daemon.go` are its two adapters. The recipe is a leaf capability,
not an action on a VM that multiple callers need, so it does not belong under
the `vm` admission rule. Extracting it leaves `vm` with the lifecycle and setup
that are genuinely its own, and gives new background-service code a home that
is not the already-large `vm` package.

The issue records the human decision: the seam lands **outside** `vm`, as a
sibling leaf package.

## Goals

- Move the detached-job recipe and both adapters into `internal/sandbox/detached`.
- No behavior change: same marker strings, launch/readiness sequence, kill
  rules, timeout defaults, log messages, and error wrapping.
- Shrink `vm`'s production and exported surface by the moved code and the moved
  account constants.
- Update the contracts and indexes that name the moved files.

## Non-goals

- Changing detached-job behavior, marker identity, or the runtime-owned job ABI.
- Extracting `vm`'s read-back, resources, worktree, provenance, adoption, or
  setup concerns.
- Introducing a generic job framework, exported recipe for third-party
  adapters, or a builder API.
- Changing the dockerd storage-driver policy or the agent `DaemonProvider`
  contract.

## Anti-goals

- A new package that imports `internal/sandbox/vm` (it would form a cycle).
- A `vm`-shaped facade over the new package that keeps the mechanism's exported
  functions in `vm`.
- Copying the marker/timeout literals into two homes.

## Constraints

- `internal/sandbox/vm` must keep importing the adapters for `SetUpSandbox` and
  `restartDaemons`; the dependency direction is `vm` → `detached` → `msb`,
  `agent`, `options`.
- Test doubles that move with their tests come along; doubles still used by
  staying `vm` tests stay in `vm` and are duplicated in the new package's test
  helpers rather than exported through a test-support package.
- Staying `vm` tests that enter the moved readiness loop must pass explicit
  short readiness windows; the package-global overrides they rely on today
  become unexported in `detached`.
- The repo test convention applies: one test file per unit (`job_test.go`,
  `service_test.go`, `dockerd_test.go`, `daemon_test.go`), with a local
  `helpers_test.go` only for shared doubles/fixtures.
- `make check` is the gate. The changelog needs a fragment under
  `changelog.d/<PR>.changed.md`.

## Approaches

### A. Sibling `internal/sandbox/detached` (chosen)

Recipe and both adapters move to a leaf package. `vm` calls
`detached.StartDockerdIfPresent` and `detached.EnsureDaemon`. The guest account
constants move to a tiny sibling `internal/sandbox/guest` so the new package
does not import `vm`.

Trades: adds two small packages; makes the leaf boundary explicit in the import
path; removes ~819 production LOC and ~2.2k test LOC from `vm`.

### B. Nested `internal/sandbox/vm/detached`

Same contents under a child path. Trades: signals "owned by vm", but it is still
a child of the package it is meant to leave, and the import path does not state
the leaf seam the issue asks for. Rejected.

### C. Recipe only in a sibling; adapters stay in `vm`

Smallest diff. Trades: leaves 425 LOC of the mechanism in `vm` and misses the
acceptance criterion that the adapters move too. Rejected.

## Design

### Package and layering

New `internal/sandbox/detached` package, package doc naming it the runtime-owned
detached-service recipe and its dockerd/agent-serve adapters. Files, all moved
with their contract comments intact:

- `job.go` ← `detached.go`: marker identity (`detachedHelper`, `jobMarkerEnv`,
  `jobMarkerBinary`, `jobAlreadyStopped`), job inspection/log-tail helpers,
  `killJobs`, `awaitJobReady`, `probeHealthy`.
- `service.go` ← `detached_service.go`: `detachedService` and
  `ensureDetachedService`, plus `resolvedReadyTimeout`.
- `dockerd.go` ← `vm/dockerd.go`: `startDockerdIfPresent` → exported
  `StartDockerdIfPresent`, its constants (`dockerdReadyCmd`, rootless paths,
  cleanup command, driver names), `dockerdArgs`, `readGuestDaemonConfig`,
  `guestSupportsFuseOverlayfs`, `prepareRootlessDockerd`, and
  `dockerdReadyTimeout`/`dockerdPollInterval`.
- `daemon.go` ← `vm/daemon.go`: `ensureDaemon` → exported `EnsureDaemon`,
  `daemonHealthFunc`/`daemonHealth`, `probeDaemonHealth`, `probeBody`,
  `daemonReadyTimeout`/`daemonPollInterval`.

No facade in `vm`: `setup_sandbox.go` calls the exported entries directly and
continues to wrap dockerd startup errors as `docker startup: %w`. `restartDaemons`
stays in `vm` because its decision (config change forces a restart), the info
line, and the warn-and-continue policy are VM setup orchestration; it calls
`detached.EnsureDaemon(..., force=true)`.

The new package imports `agent`, `msb`, `options`, `termio`, and `guest`
(`options` only for the `DaemonHealth` seam, as `vm` did). It must not import
`internal/sandbox/vm`.

### Guest account identity

Move `DefaultSandboxUser` and `RootUser` out of `vm/setup_sandbox.go` into a new
`internal/sandbox/guest` leaf package as `DefaultUser` and `RootUser`, with the
account contract stated on them. `vm` and `detached` both import it; update
`setup_sandbox.go` (startup hooks), `nested_virt.go`, `provenance.go`, and
`dockerd.go` call sites. One external reference exists:
`internal/sandbox/session/run.go` uses `sandbox.RootUser` for the `--root`
attach; it switches to `guest.RootUser` (the package keeps importing `vm` for
`ExitError`). The old `vm` names are removed rather than aliased, so `vm`'s
exported surface shrinks.

This keeps the detached package free of VM identity while leaving the rootless
dockerd command constants unchanged (cross-package constant concatenation is
legal), and avoids threading two user strings through every adapter call.

### Test move

Move `detached_test.go`, `detached_service_test.go`, `daemon_test.go`, and
`dockerd_test.go` into the new package, renaming to the unit files above
(`detached_test.go` → `job_test.go`, `detached_service_test.go` →
`service_test.go`; `daemon_test.go` and `dockerd_test.go` keep their names).

Move the doubles/fixtures used only by the moved tests out of
`vm/helpers_test.go` into `detached/helpers_test.go`: `nilResultDockerd`,
`mockShellResp`, `healthy`/`unhealthy`, `fakeDaemonProvider`,
`orderRecordingJob`, `dockerdStartSandbox`, `existsErrorFS`,
`countingSandbox`, `commandErrorSandbox`, and `assertDetachedHelperLaunch`.

Keep in `vm` the doubles still used by staying tests: `fakeAgent`,
`userRecordingSandbox`, `opencodeResolved`, `opencodeProvider`. Duplicate the
small `fakeAgent`, `userRecordingSandbox`, and `opencodeResolved`/
`opencodeProvider` fixtures in `detached/helpers_test.go`; do not export a
shared test package for them.

Move the readiness-default capture and `TestDaemonReadinessDefaults` /
dockerd equivalent to the new package's `main_test.go`, which also sets the
fast poll/timeout values and calls `mocks.InitFailFastMocks`. Drop the
daemon/dockerd overrides and capture vars from `vm/main_test.go`; keep its
hostfigures overrides and agent fixtures.

The moved timeout/poll vars are unexported, so staying `vm` tests cannot reach
them. The `SetUpSandbox` and `restartDaemons` call sites in
`setup_sandbox_flow_test.go` and `setup_sandbox_test.go` must therefore pass a
short readiness window explicitly: a `testReadinessTimeout` constant (200ms,
beside the other vm test helpers) set on `options.RunOptions.DockerReadyTimeout`
and `.DaemonReadyTimeout`, and passed as `restartDaemons`' `readyTimeout`. This
preserves today's fail-fast behaviour for an unhealthy mock instead of letting
it poll the production 60s/30s windows. No production call site changes.

### Contracts and indexes

- `specs/vm/detached-jobs.md`: repoint `internal/sandbox/vm` references to
  `internal/sandbox/detached`, update its `read_if`, and add the package's home
  and the `guest` account home to the contract. The behavioral clauses are
  unchanged.
- `specs/architecture/package-boundaries.md`: add the detached recipe as a leaf
  capability outside `vm` (import direction `vm` → `detached` → `msb`/`agent`/
  `options`), note `guest` as the shared account-identity leaf, and extend the
  `read_if` for moving this recipe.
- `index/sandbox.md`: move the four files and their tests out of the `vm/`
  entry, add a `detached/` entry, and add `guest/`.
- `adr/0002-rootless-docker-engine.md` and
  `guides/vm-oom-crash-resilience.md`: update current-location references from
  `vm/dockerd.go` / `vm/detached_service.go` to the new paths. Historical
  transcripts (for example in `guides/go-version-support.md` and
  `guides/mutation-testing.md`) keep their quoted paths.

## Behavior-preservation checklist

- Marker values `dockerd` and `agent-daemon`, the `env` marker binary, and the
  marker-less fallback are unchanged.
- `ListJobs` stays the default query (no `WithAllJobs`); `job_not_running`
  stays a non-failure.
- Readiness timeout defaults stay 30s/1s for dockerd and 60s/2s for the daemon;
  the config overrides still win when positive.
- The same verbose notes and error text are emitted; `vm`'s dockerd error
  wrapper is unchanged.
- The launch shape stays `env AGENTS_SANDBOX_DETACHED_JOB=<marker> <binary>
  <args…>` with the same users and environment.
- Dockerd still launches rootless, with the same prepare/cleanup commands,
  storage-driver selection, and `XDG_RUNTIME_DIR`.

## Verification

- `go test ./internal/sandbox/detached/ ./internal/sandbox/vm/ ./internal/sandbox/guest/`
  (the moved tests must pass unchanged in intent).
- `go test ./...` and `make check` (fmt, lint including `msb`/`integration`
  tagged files, doc-link and brain checks).
- Confirm `internal/sandbox/detached` has no import of `internal/sandbox/vm`
  (the build enforces it; the package-boundary check is the compiler).
- `make test-msb` remains the host-only smoke check for the real job ABI; no
  new behavior is introduced, so it is not a merge prerequisite beyond the
  existing host practice.

## Calls made

- Sibling leaf, not nested under `vm` (the user's choice of approach A).
- `guest` as a separate tiny package rather than passing user strings through
  adapter signatures; `session/run.go` is updated to use it.
- `restartDaemons` stays in `vm` as setup orchestration; only the adapters and
  recipe move.
- Exported names are `StartDockerdIfPresent` and `EnsureDaemon`; all other moved
  identifiers stay unexported.
- Staying `vm` flow tests pass short readiness overrides explicitly, so the
  moved timeout globals do not cost them fail-fast behaviour.
