---
description: 'Contract for reading a live project VM''s mounts, published ports, and persisted environment. The microsandbox Go SDK''s read-back config model does not carry them, so `cfg.Volumes`, `cfg.PortBindings`, and env values are absent on a read-back; the launcher instead decodes the persisted inspection envelope''s `spec` through `msb.SandboxHandle.ConfigMounts()`/`ConfigMountsStrict()`, `ConfigPorts()`, and `ConfigEnv()` (backed by `ParseConfigMounts`/`ParseConfigMountsStrict`/`ParseConfigPorts`/`ParseConfigEnv`). Consumers — reconfig detectors, live env and extra-mount apply, ports, home-volume recovery, and `sandbox inspect` — read from those sources; `reconfig` and `prepare.liveHomeVolume` degrade rather than fail when a readback is unavailable.'
read_if: 'Reading or changing how the launcher learns a live VM''s mounts, published ports, or persisted env, or diagnosing an empty `cfg.Volumes` / `mounts (0)` / silently ignored `tmp_size`, `workspace-quota`, or `ports:` change, a serve-only VM that reads as changed on every start, or live env patch/verification failures (`ConfigEnv`/`ParseConfigEnv`, `vm.applyLiveEnvModify`/`applyLiveMounts`, `internal/sandbox/msb/configenv.go`, `internal/sandbox/reconfig/plan.go`, `internal/sandbox/ports`, `internal/sandbox/vm/inspect.go`, `ProjectVMHomeVolume`/`liveHomeVolume`).'
---

# Live VM mounts, ports, and environment come from the persisted inspection envelope

## The gap

A read-back walks the SDK's persisted-config inspection. `SandboxHandle.Config()` projects it onto the
launcher's `SandboxConfig`, which models only the scalar fields the launcher compares (`Image`,
`Labels`, resources, the root disk). Mounts, published ports, and environment values are not part of
that projection, so `cfg.Volumes` and `cfg.PortBindings` are nil and env values are unavailable for any
config read back from a live VM. The scalar fields that do round-trip are why `rootDiskChange` works
and the `cfg.Volumes`/`cfg.PortBindings` readers do not.

The data is present upstream. The inspection envelope's `spec` is the persisted `SandboxSpec`
(`microsandbox-types`, `domain.rs`), whose `mounts: Vec<VolumeMount>` serializes as an internally tagged
array — one entry per mount, keyed in the launcher by its `guest` path — and whose `env` carries the
persisted `{key, value}` entries. The adapter captures the envelope's raw JSON (`ConfigJSON`) when it
resolves the handle:

```json
{"kind":"local","spec":{"env":[{"key":"FOO","value":"bar"}],"mounts":[
  {"type":"Named","name":"agents-sandbox-home-<slug>-<agent>-<ts>","guest":"/home/dev","options":{...}},
  {"type":"Bind","host":"<host repo>","guest":"/workspace","quota_mib":16384,"options":{...}},
  {"type":"Tmpfs","guest":"/tmp","size_mib":2048,"options":{...}}
]}}
```

This is exactly the shape `buildMounts` (`internal/sandbox/vm/vm_lifecycle.go`) creates, so the round-trip is
lossless for everything the launcher sets.

Published ports sit under `spec.network.ports` — the `SandboxSpec`'s `NetworkSpec` carries
`ports: Vec<PublishedPortSpec>` — with snake_case fields and the protocol spelled as the Rust variant name:

```json
{"spec":{"network":{
  "ports": [
    {"host_port":4096,"guest_port":4096,"protocol":"Tcp","host_bind":"127.0.0.1"}
  ]
}}}
```

This too is exactly the shape `ports.PublishBindings` composes, so the round-trip is lossless for the bindings the
launcher sets.

## Contract

- The single source of truth for a live VM's mounts is `msb.SandboxHandle.ConfigMounts()` (with the strict
  `msb.SandboxHandle.ConfigMountsStrict()` variant for live mount modification), backed by
  `msb.ParseConfigMounts`/`msb.ParseConfigMountsStrict` over the handle's captured persisted-inspection JSON (the
  `realSandboxHandleConfigJSON` seam); for its published ports it is `msb.SandboxHandle.ConfigPorts()`,
  backed by `msb.ParseConfigPorts` over the same JSON; and for its persisted environment it is
  `msb.SandboxHandle.ConfigEnv()`, backed by `msb.ParseConfigEnv`. `cfg.Volumes`, `cfg.PortBindings`, and
  env values must not be treated as populated on a read-back; a consumer that needs them applies
  `ConfigMounts()`/`ConfigMountsStrict()`/`ConfigPorts()`/`ConfigEnv()` first (this is the one place the read-back
  model is worked around). In `prepare`, `readLiveProjectVM` applies the first two (`applyLiveMounts`/`applyLivePorts`)
  before any detector sees the config. `vm.applyLiveMounts` reads and verifies through the strict
  `ConfigMountsStrict()` so an unknown mount variant errors before any patch or state write, while degrade-tolerant
  consumers keep the lenient `ConfigMounts()` that skips unknown variants. A config lookup or decode that failed when
  the handle was resolved is retained on the handle and reported by the config accessors, so the degrade paths below
  still work.
- `ParseConfigMounts` keys by guest path and maps the five upstream variants onto the launcher's
  `MountConfig` directly: `Bind` → `quota_mib`, `Tmpfs` → `size_mib`, `Named` → `name`, `Owned` and
  `DiskImage` for completeness. Every variant keeps the nested `options` flags (`readonly`/`noexec`/
  `nosuid`/`nodev`), and a `Bind`/`Named`/`Owned` entry also keeps its `host_permissions` and
  `stat_virtualization`. `Owned`'s `storage.kind` maps upstream's
  `"directory"`/`"disk"` onto `VolumeKindDir`/`VolumeKindDisk` — never passed through, because
  upstream spells the directory kind `"directory"`, not `"dir"`; `DiskImage`'s `format` is lowercased,
  because upstream serializes `DiskImageFormat` as the bare variant name — `"Raw"` — while the
  launcher's `Format` is the lowercase hint. An entry whose `type` is unrecognized (a newer runtime)
  is skipped by lenient `ParseConfigMounts`/`ConfigMounts` for degrade-tolerant consumers, while strict
  `ParseConfigMountsStrict`/`ConfigMountsStrict` (used by live mount modification) returns an error naming
  the unknown variant and guest path so it cannot be silently dropped from the comparison or a fingerprint
  write; a `guest`-less entry, invalid JSON, or an empty
  `config_json` is an error in both modes. A duplicated `guest` path resolves deterministically — the last entry
  wins — so a repeated mount cannot make the decision output order-dependent (see
  `specs/vm/reconfig-decision.md`).
- `ParseConfigEnv` decodes the persisted `spec.env` `{key, value}` array into a `map[string]string`,
  with duplicate keys resolved last-wins. A missing `spec.env` yields an empty, non-nil map with no error,
  so it cannot read as "all env removed"; invalid JSON or an empty `config_json` is an error. The map
  carries the persisted env only, separate from `spec.secrets`.
- Consumers and what they read:
  - `vm.applyLiveMounts` reads `ConfigMountsStrict()` to compute the extra-bind patch; an initial read
    failure or unknown variant rejects the live check before any patch, pending-record, or fingerprint
    write and follows the live-modify fallback/defer rule (`specs/vm/reconfig-decision.md`). After
    `Modify` it re-reads strictly on a fresh handle to verify the desired mounts are present; a
    verification-read failure or mismatch occurs after the VM may already have been mutated and follows
    the same fallback/defer rule: a defer retains the pre-mutation pending record for the next launch,
    while a successful fallback recreate clears it when the fresh VM's fingerprints are written
    (`OnVMCreated`/`persistFingerprints`).
    `vm.applyLiveEnvModify` likewise reads `ConfigEnv()` to compute the effective-env patch and
    verifies the post-modify persisted env equals the desired effective env (image `ENV` over host
    env); secret placeholders are not in `spec.env` (removing a host key shared with a secret removes
    it from `spec.env` while future execs keep the placeholder, pinned by the real-runtime test), and
    image-defined keys stay because they are part of the effective env.
  - `reconfig.PlanReconfig` via `resolveReconfigDecision` — `tmpSizeChange` (`size_mib` at `/tmp`), `workspaceQuotaChange`
    (`quota_mib` at `/workspace`), `homeVolumeChange` (the `name` of the `Named` mount at `/home/dev`). It degrades,
    never fails: a parse/lookup failure is logged and the run proceeds with no mounts.
  - `vm.ProjectVMHomeVolume` — the same `Named` mount for home-volume recovery (#219,
    `specs/volumes/home-volume-recovery.md`); the shared reader behind both `prepare.liveHomeVolume` and the #144 adoption path.
    It returns `(volume, exists, err)` and is **fail-closed**: a mounts-read failure returns `exists=true` with the
    error, so a caller that might destroy the VM on the strength of the result can fail closed instead of dropping its
    volume. `prepare.liveHomeVolume` is a verbose-logging wrapper that discards the error (so home-volume recovery and the
    dry-run preview keep the previous degrade behaviour).
  - `vm.InspectSandbox` — the mount list rendered by `sandbox inspect`
    (`specs/volumes/runtime-management-commands.md`, Slice 3). It reports the read failure like its `Config()` read does, so
    `sandbox inspect` never silently shows zero mounts for a VM that has them.
- A missing `spec.mounts` key is not an error — a config persisted by a runtime that does not record mounts is valid, and
  must not read as "everything changed". It yields an empty (non-nil) map. The same holds for `spec.network.ports`: a
  config without it yields no bindings, and `ParseConfigPorts` skips an entry whose protocol the launcher does not
  know (a newer runtime), mirroring the mounts treatment of unknown variants. `spec.env` follows the same missing-key
  tolerance (empty non-nil map). The ports consumers
  (`reconfig.publishReconfig` for change detection, `ports.ResolveServeHostPort` for serve-port reuse, and
  `prepare.existingServeHostPort` for the deferred-keep serve port) degrade, never fail: without the read-back every
  run would read the ports as changed and recreate the VM, which is the failure mode this contract exists to prevent.

## Deliberate non-goal

The `MountState` fingerprint for the user's extra host bind mounts (`opts.Mounts`) and the `EnvState` fingerprint for
the desired effective host env stay as change-detection sources. They cover different sets than the persisted config
read here, and replacing them with live comparisons is not part of this contract. The live readbacks compute and verify
the patch after a fingerprint reports a change; they do not decide whether a setting changed.

## Upstream

The v0.8 inspection exposes mounts, published ports, and env as untyped raw collections (`spec.mounts`,
`spec.network`, `spec.env`) rather than a typed model, and the launcher's read-back `SandboxConfig` deliberately models
none of them. The launcher keeps its own decode because it needs a typed `MountConfig` keyed by guest path, it must
skip an unrecognized mount variant (a newer runtime) on its lenient path, with a strict path that
rejects unknown variants for live modification, and it derives the launcher's
mount/volume enums from the persisted spellings. The read-back projection of the inspection's scalars lives in
`sandboxConfigFrom` (`internal/sandbox/msb/translate.go`).
