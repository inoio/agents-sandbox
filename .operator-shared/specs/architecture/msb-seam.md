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
Phase 4b (the launcher-owned read-back config model) have all landed, followed by the runtime-residue
follow-up that re-homed the runtime install/version surface behind `msb`. The SDK is now an
implementation detail of `internal/sandbox/msb` alone, with no exceptions. The sections below are the
durable contract, stated as the end state; the "Status" note at the end records what is already true.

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

## Status

- **Landed (#196 Phase 0):** the dead adapter methods deleted (`Sandbox.Stop`, `Job.ID`,
  `SandboxFS.Stat`/`ReadStream`, `VolumeHandle.IsDefault`; docker `ImageTag`/`ImageRemove`);
  `CreateVolume` resolves the created volume through `getVolume` so `realVolumeHandle` wraps one
  `*msbSdk.VolumeHandle` with direct delegation (no silent-zero type switch).
- **Landed (#196 Phase 1):** the roles and composites above; `roles_boundary_test.go` pins
  composite == role-union; the standalone role doubles; `notify`, `image`, `reprovision` and the
  narrowing-capable `session` helpers accept roles (`storage` needed none — its only contact was an
  internal seam).
- **Landed (#196 Phase 2):** the dependency-free option families flow as launcher-owned request
  types — `Shell`/`Exec`/`ShellStream` take `ExecRequest`, `AttachWith` takes `AttachRequest`,
  `ExecDetached` takes `JobSpec`, `ListJobs` takes `JobQuery`, `Stop`/`Kill`/`Destroy` take
  `LifecycleOptions`, `Logs` takes `LogQuery`, `Compact` takes `CompactionRequest` — with the
  adapter translating each through `translate.go` (defaults omitted, so a zero request emits no
  option).
- **Landed (#196 Phase 3):** the interfaces now return launcher-owned value types:
  `*StorageReport`/`StorageCategory`/`StorageItem` and `PruneRequest`/`PruneReport` (`StorageStore`);
  `JobInfo`/`JobLogEntry`/`JobLogQuery`/`LogEntry`/`Metrics` (`SandboxJobs`, `Job`, `SandboxObserver`,
  `SandboxResourceControl`); `ImageConfig`/`ImageLayer`/`ImagePruneReport` (`ImageStore`, and the
  `ImageDetail` fields); and the string-backed lifecycle enums `SandboxStatus`/`BackendKind`/
  `VolumeKind` (`SandboxIdentity.Status`/`BackendKind`, `VolumeHandle.Kind`). The `JobLogOptions` and
  `StoragePruneOptions` inputs joined the reflection register. `realVolumeHandle` wraps the SDK
  volume handle, translating only `Kind()`. `Modify`/`msbSdk.ModifyOptions` and the compaction result
  were still SDK types until Phase 4b.
- **Landed (#196 Phase 4a):** the creation path no longer speaks the SDK.
  `CreateSandbox(name, SandboxSpec)` and `CreateVolume(name, VolumeSpec)` take launcher-owned specs;
  `translate.go` gained `sandboxOptions`, the mount/port/secret/network translators (`networkConfig`
  composes gateway-DNS → deny → profile → allow), and `volumeOptions`/`volumeKindTo`. New value
  types: `SandboxSpec`/`VolumeSpec`, the mount model (`MountConfig` + the `Mount` factory for
  bind/named/tmpfs; disk/owned descriptors come from read-back), `PortBinding`/`PortProtocol`,
  `SecretEntry`/`SecretSubstitution`/`SecretEnvOptions`/`ViolationAction` + `Secret.Env`, and
  `NetworkSpec`/`NetworkProfile`. `vm` project-VM creation, the `volume`/`runtimemigration` create
  paths, and the `network`/`envsecret`/`ports`/`state/fingerprint` producers are SDK-free. The
  `SandboxConfig`/`VolumeConfig` inputs joined the reflection register.
- **Landed (#196 Phase 4b):** the read-back path no longer speaks the SDK.
  `SandboxConfigReader.Config` returns the launcher `SandboxConfig`, `ConfigMounts`/`ConfigPorts`
  return launcher `MountConfig`/`PortBinding` (translated by `sandboxConfigFrom`/`mountConfigFrom`/
  `portBindingsFrom`), and `SandboxResourceControl.Modify`/`Compact` take `ModifyOptions` and return
  `SandboxModificationPlan`/`DiskCompactionResult` (translated by `modifyOptions`/
  `modificationPlanFrom`/`diskCompactionResultFrom`). `ParseConfigMounts`/`ParseConfigPorts` build
  launcher values directly. The `ModifyOptions`/`SandboxModificationPlan`/`DiskCompactionResult`/
  `DiskCompactionDiskResult` structs joined the reflection register. Consumers migrated:
  `reconfig/plan`, `prepare/reconfig`, `pruning/compact`, `vm/inspect`/`vm_resources`/`vm_name`,
  `volume/operations`, `image/references`, `ports.ResolveServeHostPort` (and the transitional
  `ports.BindingsFromSDK` was removed). `msb.IsJobNotRunning` re-homed `vm/detached`'s `JobError`
  check, so `vm` is SDK-free. `phase4_boundary_test.go` pins the whole-module end state.
- **Landed (#196 runtime-residue follow-up):** the last exemption is gone. `msb` gained
  `PinnedRuntimeVersion()`, `EnsureRuntime(ctx)` and `InstallRuntime(ctx)` (in `msb.go`, reusing the
  private-home `runtimeConfig()` seam), and `realMsbClient.EnsureInstalled` delegates to
  `EnsureRuntime`. `internal/sandbox/runtime` retargets its `ensureRuntime`/`installRuntime` seams at
  those wrappers, drops its `msbSdk` import and `runtimeConfig()`, and `phase4_boundary_test.go` scans
  with zero residue, with `TestSDKBoundaryDetectsAnImporter` as the positive control.
- **Landed (#22):** the test doubles and the fail-fast installer left the production import graph for
  `internal/sandbox/msb/msbtest` (isolated-runtime helpers in the `msbtest/runtime` leaf), so the
  shipped binary links neither `testing` nor the mock. The mock contract above is unchanged — wide
  composite, roles never embedded, `failFastMsbClient` — only its location moved.
- **Landed (#906):** the SDK moved to the v0.8 line. `realSandboxHandle` wraps the unified
  `*msbSdk.Sandbox` and captures its identity (`Info`) and persisted-config (`ConfigJSON`) observations
  when it is resolved; `realVolumeHandle` wraps `*msbSdk.Volume` and captures its `Info` observation.
  `sandboxConfigFrom` now projects the read-back `SandboxConfigInspection` (image source, resources,
  labels), with the image reference and root-disk size decoded from the persisted `RootfsSource`; the
  `ConfigMounts`/`ConfigPorts` parsers descend into the inspection's `spec`. The launcher-owned
  interfaces, value types, and the reflection drift register are unchanged in shape, with new registers
  for the inspection, resource, `VolumeInfo` and `SandboxInfo` structs. `Connect` is status-gated so a
  read of live VM state never starts a stopped VM, and `Remove` delegates to the resource's
  identity-bearing `Destroy` so a same-name replacement fails closed.
- **Landed (#924):** the value-projection layer was cut to the behavior-bearing types. The full-mirror,
  pure-data observations are now SDK aliases (`ImageConfig`, `ImageLayer`, `ImagePruneReport`,
  `StorageReport`/`StorageCategory`/`StorageItem`, `Metrics`, `ExecFailure`, `DiskCompactionDiskResult`,
  `ModificationConflict`), so their launcher structs and `XFrom` projectors are gone and their register
  pairs with them. The register also dropped the pairs for the SDK structs the adapter only reads
  internally (`VolumeInfo`, `SandboxInfo`, and the inspection envelope), so it now covers only the
  launcher-owned input and read-back mirrors. `ImageInspect`/`ImageInspectDetail`/`ImagePrune`/
  `StorageUsage`/`Metrics` pass the SDK value through unchanged. Consumers are untouched: the aliases
  keep the launcher names, pinned by `alias_contract_test.go` and the unchanged
  `phase4_boundary_test.go`.
- **Landed (#920):** `SandboxFS` gained `CopyFromHost`/`CopyToHost`, implemented by the new
  `realSandboxFS` adapter wrapping `*msbSdk.SandboxFSOps` (returned by `realSandbox.FS`).
  Their consumer is the cwd-scoped `sandbox cp`/`copy` command
  (specs/volumes/runtime-management-commands.md).
- **Landed (#1009):** `SandboxFS.List` returns the launcher-owned `FsEntry` (SDK `FsEntry` → launcher
  `FsEntry`), projecting the SDK enum `Kind` onto a launcher string. `fsEntryProjected`/
  `fsEntryNotModeled` cover the SDK struct; the dockerd residue cleanup is the consumer.
- **Landed (#921):** `SandboxSpec` gained `NestedVirt`, projected by `sandboxOptions` to
  `msbSdk.WithNestedVirt(true)` only when set, with the field moved from `sandboxConfigNotModeled` to
  the projected set. It is a create-time option reached through the `nested-virt` config key /
  `--nested-virt` / `AGENTS_SANDBOX_NESTED_VIRT`. The read-back `SandboxConfig` gained a matching
  `NestedVirt *bool` (nil = unknown), projected by `sandboxConfigFrom` from
  `inspection.Spec.Resources.NestedVirt`; any known live `NestedVirt` that differs
  from the desired value is a recreate trigger (`reconfig.nestedVirtChange`) —
  enabling and disabling both recreate — while a `nil` (unknown) live value never
  does. The remaining create-time knobs (flat
  root disk, CPU placement, THP, named `scripts`, port connection limits, `guest_clock`) and typed
  creation progress are recorded as declines in `guides/msb-sdk-integration.md` §1.7.
- **Landed (#1109):** `ModifyOptions` projects `Env`/`EnvRemove` and `Mounts`/`MountsRemove`
  (`modifyProjected`); `Workdir` stays `notModeled` because the launcher's workdir is fixed at
  `/workspace`. `SandboxConfigReader` gained `ConfigEnv`, backed by `ParseConfigEnv` over the
  persisted inspection envelope; `MockSandboxHandle` carries seeded `Env`/`EnvErr` and records
  `ModifiedOptions`. Live apply re-resolves the handle and reads `ConfigEnv`/`ConfigMountsStrict` again to
  verify the modification rather than trusting the captured observation.
