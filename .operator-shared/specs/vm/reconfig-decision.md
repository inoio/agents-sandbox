---
description: 'Contract for the per-startup project-VM reconfiguration decision: how changed settings are detected via persisted fingerprints, which changes recreate the VM vs restart the daemon (and that a restart applies only to a VM that was already running), how a change is shown (the alone-apply warning and the value-free fingerprint entries, #230), the fingerprint-preservation invariant, the #183 seeding fix that closes the state-write race, the under-lock client deferral that keeps a VM when a client attaches before recreate, plus the per-project creation lock that also covers the recreate destroy (#397).'
read_if: 'Changing readLiveProjectVM/resolveReconfigDecision/applyReconfigHomeAction/PlanReconfig, the env/secret/network/mount fingerprints or their display entries, the nested-virt recreate trigger, the reconfig prompt or alone-apply warning, the ensure-vm.lock scope, or diagnosing a spurious VM rebuild or "network policy changed" prompt; startup hooks or dockerd missing after a boot whose plan asked for a daemon restart.'
---

# Project-VM reconfiguration decision

`PrepareSandbox` calls `resolveReconfigDecision` (`internal/sandbox/prepare/reconfig.go`) once per startup to choose between
recreating the project VM, restarting the agent daemon, or doing nothing. It returns a named `reconfigDecision`
(`Recreate`/`Restart`/`HomeAction`/`ServeHostPort`/`ServePortDeferred`) instead of a positional tuple; the home-volume
action it resolves is applied separately by `applyReconfigHomeAction`, keeping plan resolution free of home-volume side
effects. The decision is computed by `reconfig.PlanReconfig` and resolved by `reconfig.ResolveReconfig` (applied with a warning when alone, a
keep/quit[/restart] prompt when other clients are attached; see Change visibility). `ServePortDeferred` is set when a
kept VM in serve-only mode has *no reachable serve binding*: `ports.LiveServeHostPort` (the live-config rule
`ResolveServeHostPort` reuses before probing — a tag-matched serve binding, or, for a binding that records no guest port,
the fallback for a binding no user-published host port claims; a binding naming another guest port targets a different
service and is never accepted) finds none, or the config could not be read. A differing but published host port is not deferred —
`existingServeHostPort` resolves the live port, which stays reachable — so the serve-only message hands out that URL;
when deferred, `serveOnlyMessage` states the agent server is unreachable and withholds the connect URL until the next
recreate.

An unreadable config counts as deferred: no binding can be confirmed, so a freshly probed port is not printed for a kept
VM that does not carry it.

Reading the live VM is a separate step that runs first (#341). `readLiveProjectVM` looks the project VM up once,
reads its persisted config and live mounts, and reads the agent config files through one attach that it detaches
before returning (under the caller's context without its cancellation). It returns a `liveProjectVM` value that
`resolveReconfigDecision` plans from, so the decision itself neither looks up nor attaches to the VM. The handle it
read travels in `reconfigPlan.existingVM` to `EnsureProjectVM`, which reuses it instead of looking the VM up again: a
recreate destroys exactly the VM the decision judged (`specs/identity/sandbox-identity.md`), and a kept VM is connected through the
same handle, whose stale status after a long prompt is recovered by `resolveExistingVM`'s refresh-and-resume. The
second attach, in `ensure-vm`, remains: holding the read connection across the reconfig prompt and the home action
was judged not worth the ownership it would add.

## Fingerprint-backed change detection

The microsandbox SDK's `Config()` does not round-trip env, secrets, or network when reading an existing VM back, so
those changes are detected against fingerprints persisted in the per-`(slug, agent)` `state.yaml` (`state.HomeState`).
Mounts are the exception: they are read live from the persisted config JSON (`specs/vm/live-mount-readback.md`), and
`MountState` fingerprints only the user's extra host bind mounts. The fingerprints:

- `EnvState`, `SecretState`, `MountState` — content hashes. Empty applied means "no persisted state yet" and counts as
  changed **only when the desired setting is non-empty**.
- `NetworkState` — a `network.Policy.Fingerprint()` hash. Empty applied counts as changed **unconditionally**, to force
  one-time migration of VMs created before the deny-by-default network change (#86). A deny-bearing profiled policy's
  fingerprint additionally carries a `rule-order` marker, so a VM built before the egress-deny-before-profile-allow fix
  (#231) recreates once to adopt the corrected rule order; a policy whose emitted rules did not change keeps its
  historical hash and is not recreated. `BuildNetworkState` applies `Policy.Effective()`, so an unset profile fingerprints
  as the `public` default; `Fingerprint` sorts its lines, so profile and list order do not matter. Profile composition and
  its fingerprint-stability rule are in `specs/network-and-secrets/network-profiles.md`.

The host env and secret files are loaded once per launch (`envsecret.LoadEnvAndSecrets`, called in
`prepare.loadEnvFingerprints`) while the per-slug `learn-apply.lock` is held: `loadEnvFingerprints` acquires it around
the load and fingerprint derivation, failing closed if it cannot, and releases it before VM work. The `EnsureImage`
stage runs before EnsureHome and may build an image before the lock is acquired. `envsecret.LoadEnvAndSecrets` does not
acquire the lock itself: `PrepareSandbox`'s earlier secret YAML validation (`envsecret.ValidateSecretFiles`) and
`PreviewSandbox`'s validation are unlocked. The one
`envsecret.EnvSecrets` value is threaded to the fingerprint seed, `resolveReconfigDecision`, and VM creation. The
persisted `EnvState`/`SecretState` hashes and the host env and secrets baked into a newly created VM therefore come from
the same read and cannot disagree. The image's Dockerfile `ENV`, which `buildProjectVMEnv` merges on top of that host env
(winning on collisions), is not part of the fingerprint; a change there is caught by the image-digest recreate path. The
loader's warnings are emitted once instead of once per consumer (#342).

A read of an existing VM's persisted config can fail (`msb.SandboxHandle.Config()`), and `FindProjectVM` can fail to
locate a VM it cannot confirm absent. Both are treated fail-closed by `readLiveProjectVM` and `resolveReconfigDecision`:
a non-not-found lookup error is returned (the run aborts) rather than treated as "no VM"; and a `Config()` failure is
surfaced as a warning and forces a recreate through the normal `ResolveReconfig` path (a `unreadable VM config` change
label, so an attached client still gets the keep/quit prompt). Without this, `PlanReconfig` sees `cfg == nil`, returns
an empty plan, and every image/env/secret/network/mount trigger is silently skipped — leaving the VM running stale
config (#339). `PlanReconfig`'s `cfg == nil` early return stays for the genuine no-VM case only. A `ConfigMounts()`
failure in `applyLiveMounts` is deliberately different: it degrades to pre-#223 detection rather than forcing a
recreate.

Fingerprints are written by `persistConfigHashes`, which runs only when the VM was created this run (`boot ==
VMBootCreated`). A fresh home volume's state is additionally seeded with the desired fingerprints at creation
(`volume.Manager.EnsureNewHome`), so a `HomeState` is never fingerprint-less while a VM exists (see Resolution below).

## Under-lock recreate client deferral

`vm.recreateHeldVM` calls `state.CountActiveClientsChecked` under the exclusive project-VM lock for every recreate. Because
client lease acquisition takes the same lock shared, no lease can appear between the count and the destroy/create. Any
attached client or incomplete count fails closed and keeps the current VM: an ordinary recreate resolves the held existing
VM without destroying it, calls `ProjectVMCreation.OnRecreateDeferred` to reconcile the run's plan to the kept VM
(`Recreate` cleared, `HomeAction` cleared, `serveHostPort` reset to the existing binding, `ServePortDeferred` recomputed),
and warns `project VM config change deferred: <n> active client(s) attached before recreate; keeping the current VM and
deferring the change` (or `cannot confirm no active clients`).

When a VM is kept (connected, started, or a deferred recreate), `prepare.ensureVMStage` records its readable named home
mount separately from the persisted home volume; the returned `Session.HomeVolume` reports that mounted volume so the
host opener and notification watchers follow the running VM, while persisted state checks keep using the persisted home
volume so the next launch completes an interrupted replacement.

The home-volume action is applied inside the exclusive lock, through `ProjectVMCreation.ApplyHomeAction`, only after
the client count confirms a recreate and before the old VM is destroyed. A deferred recreate therefore runs no
`ApplyHomeAction`: a migrate/reset creates and commits no new volume, and an image-change `ActionKeep` does not advance
`ImageDigest`, so the persisted image/fingerprint state still differs from the desired config and the next launch
re-detects and retries the recreate without any durable recreate marker. A failed home action aborts the recreate while
the held VM is still running. `resolveReconfigDecision`'s `ActionQuit` still exits during `plan-reconfig` with no side
effects; `--dry-run-vm` (`skipVM`) never enters `ensure-vm` and keeps applying its no-VM action during `plan-reconfig`
(a migrate or reset stays uncommitted; `ActionKeep` records the digest).

## Change visibility (#230)

Every change the plan reports carries what changed, and the same list is shown whether it prompts (other clients
attached) or applies alone. Applying alone is a **warning** listing every change — never an info line with the reasons
behind `--verbose` — so a rebuild that adds a host mount or widens egress is visible before the agent attaches. It does
not ask: a confirmation gate for project-sourced changes is the trust gate's job (`../configuration/project-config-trust.md`),
and the user's own config, env, and flags stay unprompted.

- Each fingerprint persists its setting's display `entries` next to its `hash` (`state.FingerprintState`), built by the
  same `Build*State` call: env variable names, each secret's hosts/passthrough/header fields, the network policy's
  configured entries (`network.Policy.Describe`, without the fingerprint's emission markers), and each mount as
  `target ← source (access)`. **No env or secret value is ever an entry**, so a value-only change shows a note
  (`values changed`), never the value.
- The change shows the removed and added entries against the entries recorded for the running VM. `entries` absent
  (`nil`) means *not recorded* — a state written before entries existed, `HomeStateSchema` 3 — and shows
  `(previous value not recorded)` with the desired entries; a recorded empty setting persists as `entries: []`
  (`FingerprintLines.IsZero`), so it is never mistaken for unrecorded.
- Displayed values are configured input, partly project-sourced: the change list escapes control and format characters
  in every value, so a mount path cannot inject terminal sequences, reorder text, or add fake change lines.
- Values read from the live VM need no persistence: image and home volume show old → new, published ports their
  binding diff, and an agent-config restart the guest paths that differ.

## Agent-config changes restart only a daemon

An agent-config change (`ChangeFlags.AgentConfig`, compared against the recorded base, see
[main config ownership](../configuration/main-config-ownership.md)) sets `RestartDaemons` only for an agent with a
`DaemonProvider`. Provisioning writes the files on every run, so a daemonless agent (`ChangeFlags.DaemonlessAgent`)
reads them at its next start: the plan records them in `NewSessionAgentConfig`, adds no prompt-worthy change, and
`ResolveReconfig` names them in one info line, with or without other attached clients. An unresolved agent is not
treated as daemonless.

The restart applies only to a VM that was already running when the decision was read: `SetUpSandbox` takes the restart
path for `restart && !boot.Booted()` alone, because a VM this run booted owes its startup hooks, `dockerd`, and a fresh
`EnsureDaemon` start. The window this closes is a plan read against a running VM whose VM then stops or crashes before
`ensure-vm` connects — including while the reconfig prompt waits. A *stopped* VM never yields a live agent-config change
at all: `SandboxHandle.Connect` refuses a sandbox that is not running, and any failed live read yields no files, so
`live.agentConfigFiles` is empty and `ChangedAgentConfigPaths` is never compared — a change is only detected when the VM
is running and reachable. The edited config is not a change to apply: provisioning writes the files after the boot and
the fresh daemon reads them.

The plan-time wording still says the daemon restarts: `ResolveReconfig`'s alone-apply warning names a restart and
`PromptB` offers `Restart server`, although the apply path may boot the VM and start a fresh daemon instead. The config
that reaches the daemon is the same either way, so the message is intentionally unchanged.

## Invariant: preserve fingerprints on every state rewrite

Every path that rewrites a project's `HomeState` must carry the existing env/secret/network/mount fingerprints forward,
because an absent fingerprint is treated as "changed". `volume.operations.volumeOp`, `volume.Manager.ApplyHomeAction`,
and `volume.Manager.RecordHomeImage` all preserve them; `volume.Manager.EnsureNewHome` seeds them on a fresh state.
Dropping them makes the next run rebuild the VM and blame a setting (e.g. the network policy) that did not change.

## Determinism

Change detection is order-independent by design: `state.SecretsContentHash`, `state.EnvContentHash`, and
`network.Policy.Fingerprint` all sort their inputs before hashing, and `reprovision.ChangedAgentConfigPaths` compares the merged
and mirror files by map lookup and returns the differing paths sorted. The helper outputs feeding them are also kept deterministic: `reprovision.ConfigFiles.Keys`
has a single ordering authority (the merged config leads when snippets exist, the remainder sorted; callers must not
re-sort) and `envsecret.BuildSecretsFromSpecs` emits entries in sorted `EnvVar` order. Map iteration order therefore never
reaches the decision — a periodic spurious rebuild was the state-write race resolved below, not input ordering.

## Resolution (issue #183)

The spurious change came from `EnsureNewHome` writing a fingerprint-less fresh `HomeState` outside the `ensure-vm.lock`
flock, while `persistConfigHashes` ran only after VM creation. A second session could read the fingerprint-less state
after the first session created the VM but before it persisted fingerprints, and then see a bogus "network policy" (and
env/secret/mount) change — a silent rebuild when alone or a rebuild/restart prompt when another client was attached.

The invariant now held is: **a `HomeState` is never fingerprint-less while a VM exists.** The desired fingerprints are
computed once (`prepare.desiredFingerprints`) and seeded as part of the fresh-home write: `volume.Manager.EnsureNewHome`
applies `state.Fingerprints` to the new `HomeState` in one atomic write, and `persistConfigHashes` persists that same
value, so the seeded and persisted sets cannot diverge. Because state resolution runs before VM creation, the written
state already matches the desired config by the time any session can observe the VM, so the empty-applied "changed" rule
can never fire spuriously. This closes the concurrent window and the crash route (a process killed before
`persistConfigHashes` now finds a seeded state).

The deleted-state route is now handled by home-volume recovery (issue #219): when `state.yaml` is deleted while the VM
and its volume survive, `ResolveHomeVolume` adopts the volume the VM still mounts and seeds the recovered state with the
desired fingerprints, so no duplicate volume is minted, the old volume is not orphaned, and `homeVolumeChange` does not
fire. When a prior state is still readable but its recorded volume is gone, that state's fingerprints are carried
forward instead. See `specs/volumes/home-volume-recovery.md`.

The trade-off: the seed write briefly asserts "applied" before the VM exists. If creation then fails the state overstates
what is baked in, which is harmless because with no VM `PlanReconfig` short-circuits to no recreate. Recreated VMs (a
genuine config change against an existing home) still refresh fingerprints via `persistConfigHashes` after creation; the
state is never fingerprint-less on that path, so the change detected there is real.

The per-`(slug, agent)` creation flock (`ensure-vm.lock`) now also covers a recreate's teardown (#397); the identity
contract governing that destroy is in [specs/identity/sandbox-identity.md](../identity/sandbox-identity.md).

## Live mounts and the size/quota/home detectors (issue #223)

`tmpSizeChange`, `workspaceQuotaChange`, and `homeVolumeChange` compare against the live VM's mounts. The launcher reads
those from the persisted config JSON through `msb.SandboxHandle.ConfigMounts()` (`specs/vm/live-mount-readback.md`),
because the SDK's `Config()` leaves `cfg.Volumes` empty on every read-back. `readLiveProjectVM` applies that read before
`resolveReconfigDecision` calls `PlanReconfig`, so the three detectors see the VM's real `/tmp` (`size_mib`),
`/workspace` (`quota_mib`), and `/home/dev` (`Named.name`) mounts. `rootDiskChange` reads `cfg.RootDisk`, which does
round-trip, and is unaffected.

`nestedVirtChange` reads the live `nested_virt` flag from the persisted config (`SandboxConfig.NestedVirt`, projected
by `sandboxConfigFrom` from `Spec.Resources.NestedVirt`). A provider that leaves the field unavailable projects it as
nil, which is treated as unknown and never triggers, matching the unknown-values rule in
[specs/architecture/msb-seam.md](../architecture/msb-seam.md). Any known live value that differs from the desired one
fires — enabling recreates to gain guest KVM, disabling recreates to revoke it — while a value that matches keeps.

Until #223 landed, all three compared against an always-empty `cfg.Volumes` and never fired, so a changed `tmp_size`
or `workspace-quota` on an existing VM was silently ignored until an unrelated recreate — behaviour the launcher's own
docs already describe as triggering recreation.
