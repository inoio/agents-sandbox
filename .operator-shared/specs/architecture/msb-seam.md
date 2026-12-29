---
description: 'Contract for the `internal/sandbox/msb` seam - it is the launcher''s port over the microsandbox SDK, not an SDK mirror; provider-owned role interfaces composed into preserved composites, launcher-owned option/value types on the way in and out, the consumer narrowing rule, the mock strategy, and the upstream-sync guards.'
read_if: 'Changing `internal/sandbox/msb` interfaces, its roles/composites, the mock, or how a consumer package depends on it; working on issue #196 (narrowing the adapter) or its follow-ups (#22); or deciding whether a new consumer should accept a role or the composite.'
---

# The msb seam

`internal/sandbox/msb` is the launcher's abstract port over the microsandbox SDK
(`github.com/superradcompany/microsandbox/sdk/go`). It exists because there are two adapters behind it
(the real SDK client and the hand-rolled mock) and because the SDK has identity/no-op edge cases the
port normalizes (`ConfigMounts`/`ConfigPorts`/`ConfigEnv` hide upstream read-back gaps;
`IsUnsupportedOperation`/`IsReplaced`/`IsNotFound`/`IsJobNotRunning` fold error classes). It is **not**
meant to mirror the SDK: the interface method set is exactly what callers use, and SDK types are not
the seam's currency — except the sanctioned full-mirror observation aliases under "Launcher-owned
types" below.

Issue #196 narrows the adapter to that contract. Phase 0 (dead surface + the `realVolumeHandle`
silent-zero fix), Phase 1 (role interfaces), Phase 2 (launcher-owned option types), Phase 3
(launcher-owned value types and lifecycle enums), Phase 4a (the launcher-owned creation model) and
Phase 4b (the launcher-owned read-back config model), the runtime-residue follow-up, and the later
capability and boundary follow-ups have all landed. The SDK is an implementation detail of
`internal/sandbox/msb` alone, with no exceptions. The sections below state the durable contract as the
current end state.

## Roles and composites

Provider-owned role interfaces live in `msb` beside the composites. Each composite **embeds** its
roles; `composite method set == union of role method sets` is the invariant, pinned by
`roles_boundary_test.go`. The concrete adapters satisfy each role directly, so a caller narrows by
naming the role and needs no glue.

```
Client        = RuntimeInstaller + SandboxStore + VolumeStore + ImageStore + StorageStore

SandboxHandle = SandboxIdentity + SandboxLifecycleHandle + SandboxConfigReader
                + SandboxResourceControl

Sandbox       = SandboxExecutor + SandboxStreamer + SandboxAttacher
                + SandboxJobs + SandboxObserver + SandboxLifecycle
                + SandboxActivity
```

Role membership overlaps on purpose (`Shell` in `SandboxExecutor`/`SandboxStreamer`; `Metrics`/`Logs`
in `SandboxResourceControl`/`SandboxObserver`; `Destroy` in `SandboxLifecycleHandle`/`SandboxLifecycle`)
— Go collapses identical methods in the composite.

**Standalone role.** `SandboxResizer` (`ModifyWithResizeTracking`, `WaitForResizeOperations`) is
deliberately **not** embedded in `Sandbox`. The mid-session memory supervisor needs only the live
modify-wait-confirm pair, and narrowing to this role keeps that method set off the wide live
`Sandbox` composite. `realSandbox` implements it directly against the same delegation seams as the
persisted handle, so a caller that can resize may name `SandboxResizer` without taking
`SandboxResourceControl`.

**Consumer narrowing rule.** A signature narrows to a role only where the function's real need *is*
the role; a function that genuinely spans roles keeps `msb.Sandbox`. The win is per-caller honesty,
not an all-at-once rewrite, so `vm`/`pruning`/`prepare` may keep the composite.

**One sanctioned consumer-owned interface:** `notify.StreamOpener` (a two-method, SDK-option-free
shape with its `SandboxStreamOpener` adapter). Its adapter's underlying field is `msb.SandboxStreamer`;
`Watch`'s signature is unchanged. Consumer-owned interfaces are otherwise *not* the pattern — the
provider-owned split avoids an adapter per consumer.

## Launcher-owned types

- **Options in.** The interfaces take launcher-owned request structs (`SandboxSpec`, `VolumeSpec`,
  `ExecRequest`, `AttachRequest`, `JobSpec`/`JobQuery`, `LifecycleOptions`, `LogQuery`,
  `CompactionRequest`, …), never `...msbSdk.*Option`. The adapter owns one translation function per
  family, calling the SDK `With*` constructors it maps. `ExecRequest` also carries `StdinBytes []byte`
  (the guest helper's request-body path), projected to `msbSdk.WithExecStdinBytes` and listed under
  `execProjected`; `StdinPipe` and `StdinBytes` are mutually exclusive, and `execOptions` emits only
  `WithExecStdinBytes` when `StdinBytes` is non-nil (otherwise the `StdinPipe` option), so the adapter
  never relies on the SDK's last-option-wins behaviour. A launcher struct that merely embeds or
  returns an SDK option is an anti-goal.
- **Values out.** The interfaces return a launcher-owned type wherever the port adds behavior: request
  inputs, any returned type the launcher branches on, any type whose field types the launcher renames
  (an SDK enum to a launcher string), any type the launcher deliberately narrows, and any type carrying
  methods. `ImageDetail`/`ParseConfigMounts`/`ParseConfigPorts`/`ParseConfigEnv` are the existing
  model; Phase 4b added the read-back `SandboxConfig`/`RootDiskConfig`, `ModifyOptions`/
  `SandboxModificationPlan`, `DiskCompactionResult`, and the `ModificationPolicy` string enum. The
  live-resize surface is launcher-owned the same way: `SandboxModificationResult`,
  `ResizeOperation`/`ResizeStatus`/`ResizeTarget`, and the `ResizeResource`/`ResizeConvergence` string
  enums, returned by `SandboxResourceControl.ModifyWithResizeTracking`/`WaitForResizeOperations`
  (and the standalone `SandboxResizer`), and read back by
  `SandboxResourceControl.ResizeOperations` (the launcher branches on
  `ResizeStatus.Resource`/`.State`, hands the operations back for the bounded wait, and reads the
  recorded operation to confirm a matching-config memory request). `ConfigMounts`/`ConfigPorts` return
  the launcher `MountConfig`/`PortBinding`, and `ConfigEnv` returns a `map[string]string`. Aliases that must stay distinct from an SDK enum keep their
  values verbatim (e.g. `msb.SandboxStatus` string-mirrors `msbSdk.SandboxStatus` so `string(x)` and
  `==` keep working), and the sync guards below cover them. The lifecycle enums stay string-backed
  launcher types (`SandboxStatus` mirrors the SDK's string values so `string(x)` and `==` keep
  working); `JobInfo.State` and `JobLogEntry.Source` surface the SDK enum as a plain `string` because
  the launcher renames it, so no SDK enum crosses the seam.
- **Observation aliases.** A full-mirror, pure-data SDK observation with no enum field and no method is
  the seam's currency as an **alias** (`type Metrics = msbSdk.Metrics`), not a launcher struct: the
  launcher keeps the name while the compiler guards field drift, so the alias needs no projector and no
  register entry. `JobInfo`/`JobLogEntry`/`LogEntry`, `SandboxModificationPlan`, `PruneReport` and
  `DiskCompactionResult` stay launcher-owned because they rename a field type, narrow their fields, or
  carry a method.
- **Filesystem.** `SandboxFS` is a launcher-owned interface whose method set stays
  launcher-owned; the launcher `realSandboxFS` adapter embeds the SDK `*SandboxFSOps` for the
  simple read/write operations and projects the rest through testable method-expression seams
  `realSandboxFSList`/`realSandboxFSCopyFromHost`/`realSandboxFSCopyToHost`. The SDK type no
  longer satisfies the interface directly: `List` returns the launcher-owned `FsEntry`, projected
  from the SDK `FsEntry` with `Kind` as a launcher string rather than the SDK enum (drift register:
  `fsEntryProjected`/`fsEntryNotModeled`). Both transfers take plain paths and return an error; no
  SDK type crosses the seam. `CopyFromHost` does not create a missing parent directory, so the
  consumer `sandbox cp` Mkdirs a nested guest parent first.
- **Live stream handles.** A method-carrying handle the SDK returns is a launcher-owned interface, not
  an SDK alias: `MetricsStream(ctx, interval)` is declared on **both** `SandboxObserver` and
  `SandboxResourceControl` and returns the launcher `MetricsStream` (`Recv(ctx) (*Metrics, error)`;
  `Close() error`), never the SDK's `*msbSdk.MetricsStreamHandle`, which has no exported constructor.
  It sits on both roles because the watcher takes the live `Sandbox` (an
  `Observer`) while `resourceproposal.DetectAndOfferMemoryRaise` is handed a persisted `SandboxHandle`,
  whose method set comes from `SandboxResourceControl`. The adapter's `realMetricsStream` wraps the SDK
  handle, routing `Recv`/`Close` through method-expression seams (`realMetricsStreamRecv`,
  `realMetricsStreamClose`) a unit test swaps, and the `newMetricsStream` package seam returns the
  launcher interface, so a unit test exercises the wrapper without the native library; `realSandbox`
  and `realSandboxHandle` both delegate through it.
- **Target.** No production file outside `internal/sandbox/msb` imports `msbSdk`, pinned by
  `phase4_boundary_test.go` (no residue: the boundary has zero exemptions). The scan scopes to this
  module: a nested directory carrying its own `go.mod` owns its own import graph and is skipped.
  `storage`, `pressure`,
  `resourceproposal`, `image` and `session` were the first to drop it (`phase3_boundary_test.go`);
  `reconfig`, `prepare`, `vm`, `volume` and `pruning` dropped it with the Phase-4b read-back model;
  `runtime` dropped it with the runtime-residue follow-up, which moved its
  `SDKVersion`/`RuntimeConfig`/`EnsureRuntime`/`InstallRuntime` use behind `msb`'s
  `PinnedRuntimeVersion`/`EnsureRuntime`/`InstallRuntime` wrappers.

**Destination.** The adapter resolves its microsandbox destination explicitly, per operation: a
`LocalContext` carrying the launcher's private home (`configpaths.MSBHome()`), whose `Sandboxes()`
and `Volumes()` collections carry the sandbox and volume operations. The home is named explicitly
rather than read from the process-global `MSB_HOME` — production keeps the two equal, since
`runtime.ApplyHome` sets `MSB_HOME` from the same home — and `ConfigPath` stays empty so the
destination is always local. The launcher is local-only, and the SDK's image and storage surfaces,
which expose no context collection, stay ambient.

**Captured observations.** A `SandboxHandle`'s `Status`, `Image`, and
`Config`/`ConfigMounts`/`ConfigPorts`/`ConfigEnv` are a point-in-time observation taken when the handle is
resolved and never refresh. A consumer that needs the live VM state re-resolves the handle (as
`vm.FindProjectVM` does) or uses the status-gated `Connect`, which reads live. A failed config
observation is retained on the handle, so a run degrades to "config unreadable" rather than failing
the lookup.

**Error classes.** The adapter's `Is*` predicates (`IsNotFound`, `IsVolumeNotFound`,
`IsVolumeAlreadyExists`, `IsSandboxAlreadyExists`, `IsReplaced`, `IsUnsupportedOperation`,
`IsJobNotRunning`) are the seam's named error classes over the SDK's typed `*Error{Kind}`; consumers
branch on them rather than on SDK kinds. `IsJobNotRunning` is the one class the SDK does not type: it
matches `*msbSdk.JobError.Code == "job_not_running"`, an upstream gap to revisit if the SDK gains a kind.

**Unknown values.** An inspection field the provider marks `Unavailable`/`Redacted`, or that the
adapter cannot decode, projects as the launcher zero value / nil; consumers treat that as "unknown"
(`cfg.Image != ""`, `cfg.MaxMemoryMiB > 0`, `cfg.RootDisk != nil`). The `Unavailable`/`Redacted`
lists themselves are not surfaced.

## Upstream sync guards

The launcher types are a curated projection of the SDK, kept honest by three guards:

1. **The compiler** — adapter `With*` calls and field reads fail to build on an SDK rename, signature
   change, or removal.
2. **A reflection drift test** — for every SDK struct a launcher-owned type **mirrors**, a contract test
   reflects over its fields and asserts each is either projected by the launcher type or listed in a
   reason-bearing `notModeled` allowlist beside the translator (unexported fields get a "set
   internally" reason). A new upstream field fails the test on the dependabot SDK bump — the moment
   to decide whether to wire the capability. The guard is field-level, not option-level. It does not
   cover observation aliases or SDK structs the adapter only reads internally: for those the compiler
   is the sole guard, because a new field on an observation needs no decision.
3. **A documented residue** — `JobExecOption`/`JobListOption` and the `Stop`/`Kill`/`Destroy` options
   mutate unexported SDK structs (`jobExecConfig`, `lifecycleOptions`, `destroyOptions`), so
   reflection cannot see them; they reduce to plain scalars (`JobSpec`, `JobQuery`,
   `LifecycleOptions`) and drift there is compiler-only. Record this limitation in the drift test's
   doc comment.

The drift guard is reflection-based by decision: a `golang.org/x/tools/go/packages` scan of the SDK's
`With*` constructors would be complete but adds a module dependency, against `AGENTS.md`.

**SDK line.** The module tracks the SDK's v0.8 line
(`github.com/superradcompany/microsandbox/sdk/go`). v0.8 is source-breaking: it removed the SDK's
`SandboxHandle`/`VolumeHandle` snapshot types and unified the persisted handle and the live sandbox
into one `*Sandbox` resource (mutable observations moved behind context-bearing `Info`/`Config`/`Status`
lookups, and `Volume` measurements behind `Info`). The v0.7→v0.8 adapter migration landed with the
change that bumped the SDK to the v0.8 line. Because the launcher's seam interface is synchronous, the
adapter captures one `Info` and one config observation when it resolves a handle and keeps them for its
context-free identity/config methods, retaining a failed config read on the handle so a run can still
degrade to "config unreadable" rather than fail its lookup (specs/vm/reconfig-decision.md). Live
operations act on the retained resource. Crossing a further SDK line is again a deliberate adapter
migration, not a routine bump.

## The mock

The mock lives in `internal/sandbox/msb/msbtest` (package `msbtest`), outside the production import
graph. Its `MockMsbClient` (`testmock.go`) stays the wide composite double the suite already uses,
with **all callback/collection/recorder fields on the outer struct** — a promoted field from an
embedded type cannot be set in a composite literal, and ~100 test sites build
`&msbtest.MockMsbClient{…}` directly, so moving fields into embedded roles would break every literal.
Standalone role doubles (`MockImageStore`, `MockSandboxStore`, `MockStorageStore`,
`MockSandboxExecutor`, …) live in `testmock_roles.go` and are used by tests that need the small
double; they are never embedded in `MockMsbClient`. The isolation helpers (the pinned runtime home and
the post-run sandbox sweep) live in the `msbtest/runtime` leaf. `failFastMsbClient` keeps its role.
The mock files carry a `//deadcode:ignore` marker because they are referenced only by `_test.go`
files.
