---
description: 'Assessment of the agents-sandbox ⇄ microsandbox Go SDK integration after the v0.8 migration (SDK 0.8.3, pin 0.8.7): SDK capabilities the launcher still does not use, the surfaces it has declined, the adopted live env and extra-mount modification (#1109), where the adapter could adapt better, and where it can be simplified.'
read_if: 'Evaluating the SDK v0.7→v0.8 work; planning a VM feature such as warm start, pause/resume, live resize, drain, metrics streaming, snapshots, live env/mount modify, or config inspection; reviewing `internal/sandbox/msb` (the seam, `roles`, `translate.go`, the drift register, the SDK boundary); looking for seam simplification; or weighing the SDK''s SSH/SFTP or raw agent client (declined).'
---

# Microsandbox SDK integration: capability map and adaptation review

The SDK line crossed to v0.8.3: `github.com/superradcompany/microsandbox/sdk/go` (with
`sdk/go/core v0.8.3`), and the adapter was rewritten for it in three commits — the bump
(`07c2cd1b`), the adapter migration (`f00c5e11`), and adapter error-path tests (`5dd99c90`) — landed
as #906, superseding Dependabot's earlier 0.7.16 → 0.8.1 bump.

This note records what the migration actually did, what SDK capabilities remain unused, where the
adapter could still adapt better, and what the migration left on the table for simplification.
Sources are the SDK's own primary docs and sources (`microsandbox@v0.8.3`, `go@v0.8.3`,
`go/core@v0.8.3`), the merged adapter, and the updated specs
(`specs/architecture/msb-seam.md`, `specs/vm/live-mount-readback.md`).

The pin has since moved to 0.8.7. The Go surface changes from 0.8.3 are additive except the
snapshot-inspection pointer fields and positional `FsEntry`/`FsStat` literals (neither used here);
the launcher classifies the new option and observation fields it does not model in the drift register.
0.8.5's runtime and secret-store changes are in
[`research/msb-0.8.5-release-review.md`](../research/msb-0.8.5-release-review.md); 0.8.7 also brings
dangling-only image pruning, sandbox-wide secret passthrough, richer filesystem metadata, metrics
sampling controls, and host secret-store administration.

## What the v0.8 migration did

The migration keeps the seam's shape exactly: the launcher-owned role interfaces, request/value
types, and the reflection drift register are all retained; consumers are untouched. It absorbs the
source break inside `internal/sandbox/msb`:

- **Unified resource.** 0.8 removes `SandboxHandle`/`VolumeHandle` and returns a `*Sandbox` /
  `*Volume`. `realSandboxHandle` now wraps `*msbSdk.Sandbox` and captures its identity (`Info`) and
  persisted-config (`ConfigJSON`) observations when the handle is resolved; `realVolumeHandle` wraps
  `*msbSdk.Volume` and captures `Info`. The retained observations preserve the adapter's synchronous,
  context-free identity/config accessors.
- **`EnsureRunning` adopted.** `realSandboxHandle.ConnectOrStart` now calls the resource's
  `EnsureRunning` instead of the removed `ConnectOrStart`, keeping the boot-ownership read.
- **Status-gated `Connect`.** `Connect` reads live status and returns `ErrSandboxNotRunning` for a
  stopped sandbox, so a reconfig read of live VM state cannot boot a VM as a side effect.
- **Identity-bearing removal.** `Remove` delegates to the resource's `Destroy` rather than the
  name-based `RemoveSandbox`, so a same-name replacement fails closed
  (`specs/identity/sandbox-identity.md`).
- **Config inspection.** `sandboxConfigFrom` projects the new `SandboxConfigInspection` (image
  source, resources, labels); the image reference and root-disk size are decoded from the persisted
  `RootfsSource` JSON. `ConfigMounts`/`ConfigPorts` now descend into the inspection envelope's
  `spec` rather than the old `SandboxConfig` (`specs/vm/live-mount-readback.md`).
- **`BackendKind` → `ContextKind`.** The launcher's `BackendKind` enum and its consumers stay; the
  translation is now an explicit `ContextKind` switch (`ContextRemote` → the launcher's `cloud`
  spelling) instead of a raw cast.
- **Typed job enums.** `JobInfo.State`, `JobLogEntry.Source`, and the log-source filter are cast
  from the new named string types (`JobState`, `JobOutputSource`) onto the launcher's strings.
- **Unknown-not-zero.** Volume measurements read from `Info` are nil-safe: a field the provider did
  not report stays nil/zero rather than becoming a value.

Net: the migration is a mechanical, seam-preserving change. It adopts the resource object, the lazy
`EnsureRunning` preparation, the inspection envelope, and the context-kind rename, and it did not
take the opportunity to restructure the projection layer or add feature capabilities.

## 1. Capabilities the launcher still does not use

The migration added no feature capabilities. Most of the list below remains open, and most of it
already exists in the v0.7 line the launcher left, so it does not depend on this bump; only the
items marked **(0.8)** are specific to the new line. Five exceptions are now settled: metrics
streaming (§1.4), adopted by the in-session pressure watcher; idle/lifecycle (§1.2), where `Touch` and
`WithMaxDuration` are adopted and the remaining items declined; live resize (§1.3), where the
tracked modify-and-wait reports per-resource guest convergence; the create-time knobs and progress
(§1.7), where `NestedVirt` is adopted and the rest declined; and live env and next-start extra-mount
modification (§1.10), adopted by the reconfig live tiers.

### 1.1 Warm start: snapshots, checkpoints, fork, restore — settled (#915)

The launcher boots every project VM cold and pays dockerd + agent-daemon readiness on each run
(`specs/vm/lifecycle.md`, `ensure-vm`/`setup-sandbox`). The SDK can capture a prepared sandbox and
spawn from it (`docs/sandboxes/snapshots.mdx`, `docs/sdk/go/snapshots.mdx`): `Sandbox.Snapshot`
creates a history, `Checkpoint` is one immutable capture, and `SpawnSandbox` starts a child from a
group head or exact checkpoint **(0.8)**. Disk snapshots boot fresh; full snapshots save memory and
running processes and resume execution; nested-VM snapshots capture an inner Docker VM. `Fork` /
`ForkMany` create copy-on-write children. A per-agent prepared baseline was the largest untapped win
on this capability list, but the #915 spike rejected it and the launcher keeps booting cold
(`adr/0003-warm-start-snapshots.md`): a disk baseline's spawn is no faster than a cached-image boot,
full resume cannot capture the launcher's prepared state (dockerd and the daemon are runtime-managed
jobs) and is geometry-locked, and re-applying the run's secrets needs a VM restart. Mounts re-supply
cleanly — a spawned child shares the project's named home volume rather than copying it — so mounts
never blocked it.

### 1.2 Idle and lifecycle: pause/resume, drain, ping/touch, wait, max-lifetime — settled (#916)

`Touch` is adopted: the directory-load wait and `runServeOnly` hold the VM with it (`SandboxActivity`) at
`clamp(idleTimeout/2, 1s, 2s)`, replacing the silent `sleep` exec session that relied on the idle monitor treating
`active_exec_sessions > 0` as never-idle — an assumption v0.7.11 removed
(`specs/vm/detached-jobs.md`, `specs/vm/lifecycle.md`). `WithMaxDuration`, the create option that bounds a VM's
uptime since its last start, is adopted behind the opt-in `max-lifetime` config key (unset = unlimited, applied at
creation like the idle timeout; `specs/vm/idle-timeout.md`), a safety net for a leaked long-lived VM. The rest of the
section is settled as declined:

- **`Ping` — decline.** agentd readiness is implied by the sandbox status and weaker than the launcher's
  application-level probes (`docker info`, the agent health endpoint), so it says nothing the readiness waits do not.
- **`RequestDrain` / `WaitUntilStopped` / `WaitForStatus` — decline.** The launcher has no drain workflow, and
  `SandboxHandle.Stop` already waits for graceful shutdown; the waits would replace polling that does not exist.
- **`Pause`/`Resume` — decline.** Pause-on-idle needs a resident supervisor the launcher lacks, there is no command
  surface for it, and no path produces a paused VM. The idle path keeps stopping the VM (`specs/vm/idle-timeout.md`).

### 1.3 Live resize with tracked outcomes and pressure admission — settled (#917)

`Sandbox.ModifyWithResizeTracking` and a bounded `Sandbox.WaitForResizeOperationsWithTimeout` are
adopted: `vm.reconcileResourceConfig` applies a CPU/memory change and then waits on the accepted
operations, reporting each resource's `ResourceConvergenceState` (`applied`/`guest-refused`/`failed`,
or a timeout's partial reads) instead of treating the returned plan as applied. When a memory request
equals the saved config it stages no change, so the launcher confirms it with a `Sandbox.ResizeOperations`
read of the runtime's latest recorded operation, rather than assuming the guest runs that config. The
seam surfaces launcher-owned resize value types (`SandboxModificationResult`/`ResizeOperation`/`ResizeStatus`),
so no SDK enum crosses it. The local runtime produces only `accepted`/`converging`/`applied` and refuses
an unsafe shrink before dispatch with a `memory_pressure` control error, so a refused shrink reaches the
launcher as a `Modify` error. `WaitUntilResized` and the plan's own `ResizeStatus` are recorded
non-adoptions: the two-step modify-then-wait already answers completion, and the launcher branches on the
operation's own status.

### 1.4 Metrics streaming, fleet metrics, sidecar

`Sandbox.MetricsStream` is adopted: the in-session pressure watcher subscribes to it (closing the
handle and falling back to polling `Metrics` when the stream cannot start or yields no first sample)
instead of polling on a ticker (`specs/resources/resource-limit-proposal.md` §1a). 0.8.5 makes `Recv`
return `(nil, nil)` when the observed run stops: `local_metrics_stream` pins the run it first observes
and ends on stop, supersession, or removal (#2226). Before 0.8.5 it was an infinite `stream::unfold`
whose `metrics_for_sandbox` returned `Err("sandbox N is not running; metrics are unavailable")` per
tick once the run ended. The watcher accepts both terminal signals: a clean end before any sample
falls back to polling once, and after samples either a clean end or a `Recv` error ends the loop. `AllSandboxMetrics`
and the `msb-metrics` OTLP sidecar remain deferred: no fleet/status surface wants the former
(`specs/volumes/runtime-management-commands.md` excludes `sandbox metrics`; `df` and `sandbox inspect`
are the observation surface), and agents-sandbox owns no telemetry pipeline for the latter.

### 1.5 Storage diagnosis, recovery, compaction

`DiagnoseStorage`/`RecoverStorage` and the compaction result are unused beyond
`StorageUsage`/`PruneStorage`/`Compact`. `PruneStorage`'s per-object outcomes and its `Truncated`
listing cap are now carried by the launcher's `PruneReport` and surfaced by the explicit `prune`
command (#919): each failed backing warns and joins the aggregate prune error, and `--format json`
carries `runtime_memory_entries`/`runtime_truncated`. `DiagnoseStorage` and `RecoverStorage` are
recorded as deferred non-adoptions: `DiagnoseStorage` is a read-only observation path with no
hosting surface (`doctor` checks host prerequisites, not per-sandbox storage), and `RecoverStorage`
selects a disk view (`StorageRecoveryOptions.AcceptSelectedView`) and mutates storage, so wired
automatically it would be a second recovery policy beside the launcher's prune.

### 1.6 Filesystem and transfer surface

The seam's `SandboxFS` exposes `Exists`, `ReadString`, `Mkdir`, `Write`, `Read`, `Remove`,
`CopyFromHost`, and `CopyToHost`. The first six served the read-back (config/provenance)
path; `CopyFromHost`/`CopyToHost` were adopted by `sandbox cp` (#920), the bounded
host↔current-project-VM file transfer, so the SDK's file copy is now reachable through the
launcher. `List`/`Stat` (`Copy`/`Rename`/`RemoveDir`) and `ReadStream`/`WriteStream` stay
unused: directory transfer and stdout piping are out of scope, and the filesystem ticket
owns the surface (SFTP is not a second path to it; see §1.8).

### 1.7 Create-time knobs and progress — settled (#921)

`NestedVirt` is adopted: `nested-virt: true` (or `--nested-virt`, `AGENTS_SANDBOX_NESTED_VIRT`) enables guest KVM so
the project VM can run its own VMs (an inner microsandbox), applied at creation only, behind the existing
`SandboxSpec`/`sandboxOptions` seam (the field moved from `sandboxConfigNotModeled` to the projected set). It requires
host nesting support (Linux x86-64 or Apple Silicon macOS); an unsupported host fails the create. The guest is Linux
on every host and the nested device is its own kernel's `/dev/kvm` — microsandbox does not emulate it: a Linux host
exposes VMX/SVM, and Apple Silicon uses libkrun on Hypervisor.framework to expose EL2. The guest kernel creates the
node as `0600 root:root` on every boot; agentd 0.8.5 opens `/dev/kvm`, `/dev/fuse`, and `/dev/net/tun` to non-root
users, so the launcher's own `chmod 0666` (removed with the 0.8.5 bump) is no longer needed. The read-back
`SandboxConfig` carries the live `nested_virt` flag, and any known live value that differs from the desired one is a
recreate trigger (`reconfig.nestedVirtChange`) — enabling and disabling both recreate — while a `nil` (unknown) value
never does. The rest of the
section is settled as declined:

- **Flat root disk + clone strategies — decline.** The SDK documents flat roots as unsupported with patches and
  snapshots. Project VMs boot cold — #915 declined snapshot/fork warm start (§1.1, ADR 0003) — and no workload has
  shown VM creation time or filesystem throughput to be a bottleneck, so a flat root would be a speculative knob.
- **CPU placement / placement profile — decline.** Host CPU affinity for a dedicated sandbox host; falls back to
  `inherit` on macOS and when placement fails. agents-sandbox runs on the user's machine.
- **THP — decline.** A benchmark-gated memory knob whose doc default is `madvise`; no workload has shown a gain.
- **Named `scripts` — decline, including as a startup-hook delivery method.** `WithScripts` mounts `name → content` at
  `/.msb/scripts/`, but it is a create option: content is fixed at VM creation (`ModifyOptions` has no `Scripts`).
  Today `reprovision.Provision` rewrites home-provisioned hooks on every run, so editing a hook takes effect on the
  next boot of the same VM; a named-script hook would need a recreate, and it would move hook bytes into the runtime's
  persisted sandbox config instead of the home volume. The launcher's runner (`runHooksInPhase`) is delivery-agnostic,
  so the switch buys nothing it does not cost.
- **Published-port connection limits — decline.** `TCPAcceptQueueSize`/`MaxInboundTCPConnections`/`MaxTCPConnections`/
  `MaxUDPConnections` on `NetworkConfig` would bound a published port's inbound load; no launcher surface needs it, and
  the issue's rule forbids a speculative knob.
- **`guest_clock` — decline.** Not a create option in the Go SDK (restore-only, `WithRestoreGuestClock`, and reported
  by inspection); the boot clock is the runtime's job, and #808 already defaults the host time zone into the VM env.
- **Typed creation progress — decline.** `CreateSandboxWithProgress` would feed typed phases to a sink, but the
  dominant cold-start waits already have their own spinners (the Docker build in `image/docker_build.go`, the image
  load in `image/load.go`), and the SDK-side create is the fast tail. It is the plug-in point if a machine-readable
  (`--json`) create report is ever wanted; no such surface exists today.

### 1.8 SSH, agent client, services — declined (#922)

`SSH()`/SFTP and the raw agent client (`ConnectAgentSandbox`, `AgentClient`) exist and are unused;
`Service` URLs are cloud-only (`ErrCloudOnly`). All three are declined for this launcher:

- **SSH/SFTP as a transfer path — decline.** The SDK filesystem surface already carries
  `CopyFromHost`/`CopyToHost`, `List`/`Stat`, `Copy`/`Rename`/`RemoveDir`, and
  `ReadStream`/`WriteStream`; SFTP reaches the same files through an SSH session plus a second
  connection, adding a transport and credential lifecycle for no capability gain. The transfer
  capability belongs to the filesystem ticket (#920), which owns `SandboxFS`; SFTP must not be
  reopened as a second path to it.
- **SSH `Attach` as an attach transport — decline.** `SSHClient.Attach` takes only a terminal name
  and detach keys; the launcher's `AttachWith` contract carries a command, `cwd`, `user`, and `env`,
  and is used for interactive sessions and startup-hook commands alike (`session/run.go`,
  `vm/setup_sandbox.go`). SSH also reports a signal death as `128+signal`, which
  `AttachEndedAbnormally`'s guest `exit -1` detection would miss, and it opens the login shell
  rather than an arbitrary command. No robustness win justifies re-covering the attach surface with
  an SSH layer.
- **Raw agent client — decline.** `ConnectAgentSandbox`/`AgentClient` speak microsandbox's `agentd`
  CBOR frames — the layer beneath the SDK's typed `Shell`/`Exec`/`ShellStream`/`Attach`/`FS`
  wrappers the launcher already uses — and offer no capability those lack. They do not touch the
  notify seam, which reads the harness's own SSE stream through the bundled in-guest guest helper's
  `sse` verb, not `agentd`.
- **`Service`** stays out: cloud-only.

The one separable angle — making a launcher-managed VM reachable by standard tooling
(`scp`/`rsync`/editors) through the *external* SSH server (`PrepareServer`/`msb ssh serve`) — is a new
command surface and host listener, not SDK-client adoption, and is left as its own future decision.

### 1.9 Image-load materialization and registry credentials — surveyed


**`--materialize` on `msb load` is unreachable from the Go SDK, and unnecessary here.** The flag
exists only from msb v0.8.4: the pinned v0.8.3 CLI accepts no materialization option and loads
through `microsandbox_image::load_archive_with`, while v0.8.4's
`msb load --materialize layered|flat|all` calls `microsandbox_image::load_archive_with_materialization`.
The Go binding for the same operation is a fixed C ABI,
`msb_image_load_fn(cancel_id, input_path, tags_json, buf, buf_len)`, with no options slot;
`Image.Load(ctx, path, tags...)` carries only the tags. Exposing it needs an upstream ABI change (a
parameter or a second function) and a regenerated binding, so it cannot be added in this wrapper.
It also buys nothing today: the new option only adds a choice of layouts to prepare — `flat` builds
the artifact for `msb create --root-disk flat:2G --pull never`, while `layered`/`all` additionally
prepare layered artifacts. The pinned v0.8.3 `Image.Load` already materializes the layered artifacts
during load (`load_archive_with` → `materialize_cached_layers_from_paths`), before any create, and
the launcher creates a managed root disk (`RootDiskMiB` → `RootDisk.Managed`) unless a system
managed config overrides `sandbox_defaults.oci.root_disk`, which takes precedence over the SDK
options even under the launcher's private home. Revisit materialization whenever the effective disk
is flat, not only if the launcher itself adopts one.

**Registry credentials stay out of the msb create.** Without a managed registry-auth override, the
runtime's local pull resolves credentials in this order: explicit SDK auth (`WithRegistryAuth`) → the
OS keyring written by `msb registry login` → the microsandbox config's
`registries.hosts.<host>.auth` → Docker's `~/.docker/config.json` credential helpers. A managed
`registries.hosts.<host>.auth` takes precedence over all of them, including explicit SDK auth, and a
managed `auth: null` forces anonymous access. Passing `WithRegistryAuth` would *override* that richer
lookup rather than feed it. The launcher does not normally use msb's pull path at all: `translate.go`'s drift
register records `PullPolicy`, `RegistryAuth`, `RegistryCACerts` and `RegistryInsecure` as
deliberately unset because the image stage normally guarantees the runtime image is already cached
(`Image.Load` after the Docker build, see `specs/runner-image/image-cache-refresh.md`). The exception
is a failed cache refresh after a v0.7-to-v0.8 crossing: it warns and continues, and `EnsureLoaded`
accepts the stale entry, which v0.8 then treats as remote and may pull, producing the documented
`Not authorized` error.

The path that does need registry credentials is the in-VM Docker engine (base-image pull and build).
That engine never reads the Docker CLI config, so the launcher resolves credentials on the host
through `docker/cli` and sends them per request (`X-Registry-Auth` / `X-Registry-Config`,
`internal/sandbox/docker/registryauth.go`). microsandbox cannot serve that path — it is a different
daemon and API. If an msb pull ever becomes a real path, rely on the runtime's own resolver (or its
`registries.ca_certs` for a corporate CA) instead of passing explicit auth.

### 1.10 Live env and next-start mount modification — adopted (#1109)

`ModifyOptions.Env`/`EnvRemove` are adopted for env-only changes with
`ModificationPolicyNoRestart`: the launcher computes the patch against the effective env (image `ENV` over host env),
restarts the agent daemon when the VM stays running, and verifies a fresh handle's `ConfigEnv()` before persisting
`EnvState`. `ModifyOptions.Mounts`/`MountsRemove` are adopted for extra configured bind mounts with
`ModificationPolicyRestart`: the launcher stops/restarts the same VM (or persists for its next start), preserves the
root disk and home volume, verifies the fresh strict `ConfigMountsStrict()` readback, records the durable pre-mutation
`PendingLiveModify` record before `Modify`, and commits `MountState` + clears the record only after boot-scoped setup
succeeds (reporting `VMBootStarted` so boot setup reruns). `ConfigEnv`/`ParseConfigEnv`
and strict `ConfigMountsStrict`/`ParseConfigMountsStrict` join `ConfigMounts`/`ConfigPorts` on `SandboxConfigReader`
over the same persisted inspection envelope; lenient `ConfigMounts` keeps its unknown-variant skip for degrade-tolerant
consumers. Mixed env+mount changes and every creation-time setting still recreate, and a failed
live modify falls back to recreate (or defers when attached). `Workdir` stays `notModeled` because the launcher's
workdir is fixed at `/workspace` and has no configurable setting. Published ports and secrets are not part of this
adoption: both remain recreate paths, with #1276 tracking a restart-backed port assessment and #1277 a live or
restart-backed secret assessment.

## 2. Where further adaptation is possible

The migration settled the mechanical break but left several places where the adapter is thinner or
thicker than it could be. #923 settled §2.1, §2.2, §2.4, and §2.5 as recorded decisions; §2.3 remains
the documented non-goal.

### 2.1 Explicit destination adopted; image and storage stay ambient

The adapter now resolves a `LocalContext{Home}` per operation and routes every sandbox and volume
operation through its `Sandboxes()`/`Volumes()` collections (the `localContext` seam in `client.go`),
instead of the ambient package-level `GetSandbox`/`CreateSandbox`/`ListSandboxesWith`/`GetVolume`/…
functions. The destination is named explicitly rather than read from the process-global `MSB_HOME`,
which is the same reason the launcher pins its private home. Resolution is per call, as the SDK
resolves its configured context per operation. That per-call resolution re-runs the catalog open each
time; upstream #2319 documented that a call cancelled inside that window left `install_exclusive`
held by the live process for 30 minutes, so every later call in that process failed. 0.8.7 fixed
that (#2323) by releasing the lease when the catalog open is dropped; retaining one `LocalContext`
for the process remains a possible optimization but the 30-minute wedge no longer applies. The
package-level functions remain only for the
context-less image and storage surfaces (`msbSdk.Image.*`, `StorageUsage`/`PruneStorage`), for which
the SDK exposes no context collection; `GetRunningSandbox`/`Sandboxes.GetRunning` stays unused, since
`Connect` keeps its own status gate and deliberate `ErrSandboxNotRunning` construction.

### 2.2 Captured observation: the snapshot stays (decided, #923)

Because the seam interface is synchronous and 0.8's identity/config reads are context-bearing, the
migration snapshots `Info`/`ConfigJSON` when a handle is resolved and keeps them; it retains a
failed config read on the handle so a run degrades to "config unreadable" rather than failing the
lookup. The decision keeps that snapshot: `Status()`, `Image()`, and `Config()` are a documented
point-in-time contract (`specs/architecture/msb-seam.md`), a consumer that needs current state
re-resolves the handle, and the freshness-critical path already reads live through the status-gated
`Connect`. No `LiveStatus`/`LiveConfig` seam method is added, because no consumer needs one and it
would only invite a stale/live mismatch.

### 2.3 The mounts/ports/env read-back is now a documented non-goal, but still hand-rolled

`specs/vm/live-mount-readback.md` states the new contract: the inspection envelope's
`spec.mounts`, `spec.network.ports`, and `spec.env` are untyped raw collections, so the launcher keeps its own
`ParseConfigMounts`/`ParseConfigPorts`/`ParseConfigEnv` decoder (internally tagged `VolumeMount`, snake_case fields,
Rust variant spellings, `directory`→`dir` remapping, `key`/`value` env entries). The removal of the old
`mountConfigFrom`/`mountConfigsFrom`/`mountOwnerFrom` projections is a genuine simplification; the raw decoder
remains because the SDK still does not expose a typed mount/port/env model. That is correct as stated — the further
adaptation, if any, belongs upstream.

### 2.4 Typed errors: the predicates stay (decided, #923)

The seven `Is*` predicates in `msb/errors.go` are the seam's named error classes over the SDK's
typed `*Error{Kind}`; consumers branch on them rather than on SDK kinds, which is exactly what the
port normalizes. They stay rather than becoming launcher sentinels: Go matches by asking the
*returned* error whether it is the target, so a sentinel layer would have to wrap essentially every
SDK error, and one unwrapped path would silently break the contract. `IsJobNotRunning` is the one
class the SDK does not type — it matches the bare `job_not_running` string, recorded in the seam spec
as an upstream gap to revisit if the SDK gains a kind. The SDK's further typed kinds
(`ErrSandboxNotRunning`, `ErrSandboxStopTimedOut`, `ErrSandboxStillRunning`,
`ErrModificationNotConfirmed`, the 0.8 `ErrResizeWait`/`ErrResizeTimeout`, the snapshot-recovery
kinds) stay unadopted until a consumer branches on them.

### 2.5 New-line-only items: enums and inspection unknowns (decided, #923)

The typed enums stay launcher string enums: the launcher's string-backed lifecycle types
(`SandboxStatus`, `BackendKind`, `VolumeKind`, `LogSource`) are the seam's currency, a launcher type
that renames an SDK enum stays launcher-owned, and `JobInfo.State`/`JobLogEntry.Source` therefore
surface as plain strings rather than new launcher enum types (`JobInfo.State` has no consumer today).
The `SandboxConfigInspection`'s `unavailable`/`redacted` lists stay unsurfaced: an unavailable or
undecodable field projects as the launcher zero value/nil, and consumers treat zero/nil as "unknown"
(`cfg.Image != ""`, `cfg.MaxMemoryMiB > 0`, `cfg.RootDisk != nil`). The lean `sdk/go/local` package
remains available and unused.

## 3. Simplification opportunities (unchanged, and now larger)

The migration grew the adapter rather than shrinking it: it added five drift-register pairs
(`sandboxConfigInspection`, `sandboxInspectionSpec`, `sandboxResourceInspection`, `volumeInfo`,
`sandboxInfo`, each with a `notModeled` reason map), new raw-JSON decode helpers
(`decodeInspectionRootfs`, `persistedRootDisk`, `imageFromInspection`), and cast helpers, while
keeping the launcher-owned interfaces and value types unchanged in shape. The ~3,494-line adapter and
its ~397-line register are still the dominant cost.

### 3.1 Collapse the value-projection layer

Roughly 25 of `translate.go`'s functions are field-for-field `XFrom` projectors over ~24 SDK
structs, backed by the launcher value-type declarations and the reflection drift register. Many
projected fields are never read by a consumer (`ImageLayer` fields, most `Metrics` counters,
`JobInfo.RuntimeBootID`, `DiskCompactionResult` timing fields). Options, in increasing order of
change: shrink each projection to the fields consumers read; return the SDK value directly for
observation-only structs (`Metrics`, `JobInfo`, `StorageReport`, `ImageLayer`, `LogEntry`) and keep
launcher types only where behavior differs; or replace the reflection drift test with the compiler by
letting the SDK type flow. The migration makes this harder to defer: it added registers for the
inspection/resource/`Info` structs specifically to keep the projection complete.

### 3.2 Delete the duplicate factories

`msb.Mount.Bind/Named/Tmpfs` duplicate `msbSdk.Mount.*` and convert back through them, and the
`Secret.Env` factory is reimplemented in both `internal/sandbox/msb` and
`internal/sandbox/envsecret`. Where a launcher factory adds no policy, the SDK factory can be the
only builder. (The migration removed the read-back `mountConfigFrom`/`mountOwnerFrom`, so the
remaining mount duplication is only on the creation side.)

### 3.3 Reconsider the role split

Three composites over 15 roles, with deliberate overlap (`Shell` in `SandboxExecutor`/
`SandboxStreamer`; `Metrics`/`Logs` in `SandboxResourceControl`/`SandboxObserver`; `Destroy` in two
lifecycle roles). Most consumers still take the composite (`vm`, `prepare`, `pruning`, `volume`,
`runtimemigration`), and several roles are single-consumer. The migration adds more delegation seams
to the same structure; the invariant machinery (`roles_boundary_test.go`) still outweighs the
narrowing win so far.

### 3.4 The test seam surface

Dozens of package-level function-pointer variables exist so unit tests can replace SDK method
expressions without the native library, plus the `imageSpoolFile` interface and the
`Get`/`skipRuntimeInstall`/`IsRealClient` globals. The migration replaces handle method expressions
with resource ones and adds more (`realSandboxName`, `realSandboxID`, `realSandboxInfo`, …). Worth
weighing against moving these tests to the `msb`-tagged suite that already exercises the real client.

### 3.5 Status classification

`GetVMStatus` maps the SDK status string to a launcher class with a fail-closed unknown branch. The
migrated reader keeps the mapping on the captured `Info.Status`; a small semantic status value on
the seam would collapse the mapping and its unknown branch.

## 4. State and next steps

- The v0.8 migration has landed as #906 (`changelog.d/906.changed.md`), including its refinement in
  `internal/sandbox/msb` — the identity-bearing `Remove` via `Destroy` and the volume-orphan cleanup.
  The launcher-owned seam and its live-VM read-back behaviour are unchanged.
- The capability work in §1 is independent of the SDK line — nearly all of it was available on the
  v0.7 pin — so it can proceed as feature work. Warm start (§1.1) is settled *against* by #915
  (`adr/0003-warm-start-snapshots.md`).
- The simplification work in §3 is orthogonal to the migration and was explicitly not taken; if it is
  wanted, do it as its own change so the projection reduction and its drift-register shrink stay
  reviewable.
- #923 settled §2.1/§2.2/§2.4/§2.5: the adapter resolves an explicit `LocalContext` for sandbox and
  volume operations, and the captured-observation, error-class, enum, and unknown-value decisions are
  recorded in `specs/architecture/msb-seam.md` with pinning tests. §2.3 (the mounts/ports read-back)
  still stands as the documented non-goal, its further adaptation belonging upstream.
- #921 settled §1.7: `nested-virt` is adopted (guest KVM, so the VM can run its own VMs), and the flat
  root disk, CPU placement, THP, named `scripts`, port connection limits, `guest_clock`, and typed
  creation progress are recorded as declines.
- #1109 settled §1.10: live env modification (`Env`/`EnvRemove`, `ConfigEnv`) and next-start extra-mount
  modification (`Mounts`/`MountsRemove`, `PolicyRestart`) are adopted; `Workdir` stays not modeled because the
  launcher has no configurable workdir, while published ports and secrets remain recreate paths tracked in #1276
  and #1277.

## References

- The v0.8 migration (#906): `07c2cd1b` (bump to 0.8.3), `f00c5e11` (adapter migration),
  `5dd99c90` (error-path tests).
- `.operator-shared/specs/architecture/msb-seam.md` — the `#906` status bullet and the
  "SDK line" paragraph.
- `.operator-shared/specs/vm/live-mount-readback.md` — the mounts/ports/env read-back contract
  and its non-goal.
- `.operator-shared/specs/vm/reconfig-decision.md` — the live env and extra-mount reconfiguration
  contract.
- `microsandbox@v0.8.3/docs/migrations/v0.8.mdx`, `docs/changelog/v0.8.0.mdx`, `COMPATIBILITY.md`.
- `microsandbox@v0.8.3/docs/sandboxes/{lifecycle,snapshots,tuning,metrics,volumes,overview}.mdx`,
  `docs/sdk/{overview,setup,storage}.mdx`, `docs/sdk/go/{sandbox,snapshots,execution,filesystem}.mdx`.
- `sdk/go@v0.8.3/aliases.go`, `sdk/go/core@v0.8.3/config_inspection.go`.
