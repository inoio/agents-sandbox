---
description: 'Contract for the per-startup project-VM reconfiguration decision: fingerprint-backed change detection, the recreate, daemon-restart, live-env, and extra-mount tiers, change visibility and attached-client prompts, selected fingerprint and durable pending-marker writes, the fingerprint-preservation invariant, and the per-project creation lock.'
read_if: 'Changing readLiveProjectVM/resolveReconfigDecision/applyReconfigHomeAction/PlanReconfig/ResolveReconfig, live env or extra-mount modification (vm.applyLiveModify, ConfigEnv, ConfigMountsStrict, prompts/warnings), the env/secret/network/mount fingerprints or their display entries, nested-virt or size/quota/home recreate triggers, the ensure-vm.lock scope, or diagnosing a spurious VM rebuild, "network policy changed" prompt, or missing startup hooks/dockerd after a daemon-restart plan.'
---

# Project-VM reconfiguration decision

`PrepareSandbox` calls `resolveReconfigDecision` (`internal/sandbox/prepare/reconfig.go`) once per startup to choose between
recreating the project VM, restarting the agent daemon, applying a live env or extra-mount modification, or doing
nothing. It returns a named `reconfigDecision`
(`Recreate`/`Restart`/`ModifyEnv`/`ModifyMounts`/`FallbackRecreate`/`HomeAction`/`ServeHostPort`/`ServePortDeferred`)
instead of a positional tuple; the home-volume action it resolves is applied separately by `applyReconfigHomeAction`,
keeping plan resolution free of home-volume side effects. The decision is computed by `reconfig.PlanReconfig` and
resolved by `reconfig.ResolveReconfig` (applied with a warning when alone, a keep/quit[/restart] prompt when other
clients are attached; see Change visibility and Live env and extra-mount modification). `ServePortDeferred` is set when a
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
The managed mounts (`/home/dev`, `/workspace`, `/tmp`) are read live from the persisted config JSON
(`specs/vm/live-mount-readback.md`), and `MountState` fingerprints only the user's extra host bind mounts. Live env
and extra-mount application reads the persisted env/mounts separately to compute and verify its patch; change detection
stays fingerprint-backed. The fingerprints:

- `EnvState`, `SecretState`, `MountState` — content hashes. Empty applied means "no persisted state yet" and counts as
  changed **only when the desired setting is non-empty**.
- `NetworkState` — a `network.Policy.Fingerprint()` hash. Empty applied counts as changed **unconditionally**, to force
  one-time migration of VMs created before the deny-by-default network change (#86). A deny-bearing profiled policy's
  fingerprint additionally carries a `rule-order` marker, so a VM built before the egress-deny-before-profile-allow fix
  (#231) recreates once to adopt the corrected rule order; a policy whose emitted rules did not change keeps its
  historical hash and is not recreated. `BuildNetworkState` applies `Policy.Effective()`, so an unset profile fingerprints
  as the `public` default; `Fingerprint` sorts its lines, so profile and list order do not matter. Profile composition and
  its fingerprint-stability rule are in `specs/network-and-secrets/network-profiles.md`.

The host env and secret files are read once per run (`envsecret.LoadEnvAndSecrets`, in `PrepareSandbox`) and the one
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
failure in `prepare.applyLiveMounts` is deliberately different: it degrades to pre-#223 detection rather than forcing a
recreate, while a `ConfigMountsStrict()` failure in `vm.applyLiveMounts` follows the live-modify fallback/defer rule.

Fingerprints are written by `persistConfigHashes`, which runs when the VM was created this run (`boot ==
VMBootCreated`). A verified live env or extra-mount modify writes only the applied kind's fingerprint through
`persistEnvState`/`persistMountState` (`state.WithHomeState`), preserving every other `HomeState` field; the same
transaction sets the matching durable pending marker (`PendingDaemonRestart` with `EnvState` for a running daemon
agent, including a stale-fingerprint no-op, `PendingBootSetup` with `MountState` for a changed mount modify), set-only
on persist. Each marker write stamps an ownership token (`PendingDaemonRestartToken`/`PendingBootSetupToken`), and
`vm.SetUpSandbox` is the sole owner of clearing them: `PendingDaemonRestart` clears after a daemon restart or fresh
daemon start succeeds, `PendingBootSetup` after boot-scoped setup completes, and each clear compares the token it owns
so a superseded launch cannot erase a newer marker; a provisioning failure leaves both markers set. A live env modify
also records a set-only `PendingEnvReconcile` before `Modify` can mutate the VM and clears it in the verified
`EnvState` transaction (or in a recreate's full fingerprint write), so a verification or state-write failure is
reconciled on a later launch even if the persisted fingerprint matches the restored host env. A mount modify that
restarts an active VM (`msb.IsSandboxActive`) also records a set-only `PendingBootSetup` as soon as `Modify` returns
changed, before post-modify verification, leaving `MountState` untouched. `resolveReconfigDecision` treats
`PendingEnvReconcile` as an env change independently of the fingerprint comparison, and honors a persisted
`PendingDaemonRestart` only on a later launch whose env/secret/network/mount fingerprints and image digest are all
current and whose plan has no other action (including an agent-config restart or a non-fingerprinted recreate trigger)
that may have been deferred by keep, scheduling `decision.Restart` for a daemon agent when not recreating; a
keep-deferred change therefore never triggers the old restart. A failed live modify writes no fingerprint (the set-only
env-reconcile and active-mount boot markers are the pre-verification exceptions), and a fallback recreate writes all
desired fingerprints on `VMBootCreated`; a write error after a successful live modify warns and continues, leaving the
old fingerprint for an idempotent retry on the next run (a failed combined mount-state write retries the set-only boot
marker so the boot obligation survives even if reconnect then fails). A fresh
home volume's state is additionally seeded with the desired fingerprints at creation
(`volume.Manager.EnsureNewHome`), so a `HomeState` is never fingerprint-less while a VM exists (see Resolution below).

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

## Live env and extra-mount modification (#1109)

`PlanReconfig` assigns env and extra host bind mounts to live tiers only when no recreate trigger is present:

- **Env only** (with or without an agent-config change) sets `ModifyEnv`; for an agent with a daemon it also sets
  `RestartDaemons`, while a daemonless agent updates future commands without a restart.
- **Extra mounts only** (with or without an agent-config change) sets `ModifyMounts`; a daemon agent-config change
  still preserves `RestartDaemons` so an empty mount delta that stays connected restarts the daemon, while a mount
  delta that stops/starts the VM lets the boot result run boot-scoped setup instead of the restart branch. A
  daemonless agent-config change keeps `NewSessionAgentConfig` and is announced after the mount resolution, including
  when the user keeps the current VM.
- **Env and extra mounts together** recreate, showing the mount diff and folding env, secret, and agent-config lines.
- **Any existing recreate trigger still wins** and folds live-eligible changes into the recreate: image, `/tmp` size,
  `/workspace` quota, home volume, root-disk shrink or unknown size, nested virtualization, memory above the boot
  maximum, published ports, network policy, secrets, and an unreadable VM config. A mount change is listed whenever it
  contributes to a recreate.

**Env apply.** The desired effective env is the image's Dockerfile `ENV` layered over the host env
(`vm.buildProjectVMEnv`). `vm.applyLiveEnvModify` reads the live persisted env through `ConfigEnv()`; a readback failure
follows the fallback rule. It sets `ModifyOptions.Env` to every desired effective key whose live value differs or is
absent, and sorted `ModifyOptions.EnvRemove` to every live key absent from the desired effective env. Image-defined keys
stay because they are part of the effective env; secret placeholders are not part of `spec.env` and the runtime also
protects a removal targeting a placeholder. Before a changed env calls `Modify`, it records the set-only
`PendingEnvReconcile` marker; a marker-write failure follows the fallback rule without mutating the VM. It calls
`Modify` with `ModificationPolicyNoRestart`, treats any error or non-empty plan conflicts as failure, re-resolves the
VM handle, and requires the same VM identity and `ConfigEnv()` equal to the desired effective env via `maps.Equal`
before writing `EnvState` (clearing `PendingEnvReconcile`) and, when the VM was already active at the fresh read
(`msb.IsSandboxActive`) with a daemon, `PendingDaemonRestart` in the same transaction — including on a
stale-fingerprint no-op where the live env already matches, so a failed state write or a failed restart cannot lose
the daemon obligation. A verification or identity failure follows the fallback rule and leaves `PendingEnvReconcile`
set; a state write error warns and continues with the marker for the next launch. Running processes, startup hooks, dockerd, and existing detached jobs keep their
old environment. When the VM was already active and stays connected, the
resolved restart action restarts the agent daemon so it and its children see the new environment, clearing
`PendingDaemonRestart` only after the restart succeeds and only while its ownership token still matches; a stopped VM
booted by this run starts a fresh daemon with the new environment and needs no extra restart, and a fresh daemon start
clears any stale pending marker. A daemonless agent never sets the marker. `Workdir` stays `notModeled` at the fixed
`/workspace` because the launcher has no setting that changes it.

**Mount apply.** `vm.applyLiveMounts` reads live mounts through the strict `ConfigMountsStrict()` and ignores the
managed targets `/home/dev`, `/workspace`, and `/tmp`; an unknown mount variant is an error that rejects the live
check before any patch or state write. Every other live mount must be a bind; a readback failure or non-bind extra
mount follows the fallback rule. `ModifyOptions.Mounts` replaces desired bind targets that are missing or differ in
source, readonly, or the launcher-expressible bind flags; unset launcher defaults compare equal to the runtime's
persisted concrete defaults (`stat_virtualization` `strict`, `host_permissions` `private`), while real differences such
as `relaxed` or `mirror` still replace the mount. Sorted `MountsRemove` removes extra live binds no longer desired.
Before calling `Modify` for a non-empty delta, the apply path re-checks attached clients with
`state.CountActiveClientsChecked` under the exclusive apply lock and defers without mutating the VM or state on any
attached client or an incomplete count (client lease acquisition takes the same project-VM lock shared, so no lease can
appear between the check and the restart). `Modify` uses `ModificationPolicyRestart` when the delta is non-empty: on an
active VM (`msb.IsSandboxActive`) it stops and starts the same VM, and on a stopped VM it persists the mounts for the
next start. An empty delta with a stale fingerprint skips `Modify` and still self-heals the fingerprint (and preserves
any existing `PendingBootSetup`). As soon as `Modify` returns changed on an active VM the launcher performs a set-only
`PendingBootSetup` marker write before post-modify verification, so the boot obligation is durable even if
verification fails or a later step defers; it leaves `MountState` untouched. After `Modify`, the launcher re-resolves
the same VM identity and requires a fresh `ConfigMountsStrict()` readback to leave no desired delta before writing
`MountState` together with `PendingBootSetup` (and its ownership token) before reconnecting; an empty delta writes only
`MountState`, set-only, preserving any existing marker, and the pre-connect state callback re-reads persisted pending
markers under the VM lock so a launch whose stale plan missed an earlier launch's boot marker still runs boot-scoped
setup with its persisted token. The same VM keeps its root disk and home volume. When a changed
active VM's `ConnectOrStart` reports `VMBootConnected`, the ensure path reports `VMBootStarted` so `SetUpSandbox` runs
startup hooks, starts/probes dockerd, and ensures the agent daemon with the new mounts visible. The marker survives a
failed reconnect or setup and makes the next connected launch run boot-scoped setup; `SetUpSandbox` clears it only
after that setup succeeds and only while its ownership token still matches (and `restart && !boot.Booted() &&
!pendingBootSetup` guards the restart early return).

**Locking, fallback, and prompts.** The live apply runs in the ensure-vm stage under the exclusive per-`(slug, agent)`
`ensure-vm.lock`; it re-resolves and verifies the same VM identity (ID when available, else name) under that lock and
releases the lock before a fallback recreate reacquires it. Any readback error, non-bind extra mount, SDK error, plan
conflict, identity mismatch, or post-modify verification mismatch follows the fallback rule. With `FallbackRecreate`
true (no other clients attached, or the alone-authorized mount path), failure returns to the exclusive recreate
block, which re-checks `state.CountActiveClientsChecked` immediately before destroying the VM: zero confirmed clients
warns `recreating the project VM` and recreates, while any client attached or an incomplete count (fail closed) warns
and defers with no further fingerprint change and no new marker (an early set-only mount boot marker may already be set under the exemption above) and without a recreate warning. Because client lease acquisition
takes the project-VM lock shared, no client can acquire a lease and attach between that count and the destroy. With
`FallbackRecreate` false (an attached env change, whether daemonless or after the user chose Restart server), failure
warns, clears the pending restart action through `OnLiveModifyDeferred`, writes no fingerprint, and defers the change so
the next launch retries; an env failure may leave the pre-modify `PendingEnvReconcile` marker and an active mount
failure may leave the pre-verification `PendingBootSetup` marker. Selected fingerprint and follow-up-token writes
happen only after verified success and preserve every other `HomeState` field; the only writes before verification are
the set-only `PendingEnvReconcile` marker for a changed env modify and the set-only `PendingBootSetup` marker for an
active VM a mount `Modify` already restarted.

When alone, the warning action is `restarting the project VM` for a mount change, `restarting the agent daemon` for an
env change on a daemon agent, and `updating environment variables for new commands` for a daemonless agent. With other
clients attached, a mount change uses the VM keep/quit prompt (`restarting the VM ... disconnect`), and keep skips the
live modify; a mount change that also carries a daemon agent-config restart keeps that restart request for an empty
mount delta but uses only the mount prompt (no daemon prompt); an env change on a daemon agent uses the server
keep/quit/restart prompt, where keep skips the modify and restart returns `ModifyEnv` + `Restart` with
`FallbackRecreate=false`; a daemonless env change logs one info line and applies without a prompt. Recreate prompts and the default keep/defer choice are unchanged.

## Agent-config changes restart only a daemon

An agent-config change (`ChangeFlags.AgentConfig`, compared against the recorded base, see
[main config ownership](../configuration/main-config-ownership.md)) sets `RestartDaemons` only for an agent with a
`DaemonProvider`. Provisioning writes the files on every run, so a daemonless agent (`ChangeFlags.DaemonlessAgent`)
reads them at its next start: the plan records them in `NewSessionAgentConfig`, adds no prompt-worthy change, and
`ResolveReconfig` names them in one info line, with or without other attached clients. An unresolved agent is not
treated as daemonless.

The restart applies only to a VM that was already active when the decision was read: `SetUpSandbox` takes the restart
path for `restart && !boot.Booted() && !pendingBootSetup` alone. A VM this run booted or carrying `PendingBootSetup`
runs the boot-scoped path (startup hooks, `dockerd`, and the daemon setup), and a connected VM carrying
`PendingBootSetup` with `restart` set forces the requested daemon restart after provisioning while still running the
boot phases; a newly booted VM keeps the non-forced fresh daemon start. The window this closes is a plan read against a running VM whose VM then stops or crashes before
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
and `volume.Manager.RecordHomeImage` all preserve them; `volume.Manager.EnsureNewHome` seeds them on a fresh state;
`prepare.persistEnvState`/`persistMountState` update only the selected fingerprint through `state.WithHomeState`.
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
`/workspace` (`quota_mib`), and `/home/dev` (`Named.name`) mounts. The live extra-mount apply reads and verifies
through the strict `ConfigMountsStrict()` accessor. `rootDiskChange` reads `cfg.RootDisk`, which does round-trip, and is unaffected.

`nestedVirtChange` reads the live `nested_virt` flag from the persisted config (`SandboxConfig.NestedVirt`, projected
by `sandboxConfigFrom` from `Spec.Resources.NestedVirt`). A provider that leaves the field unavailable projects it as
nil, which is treated as unknown and never triggers, matching the unknown-values rule in
[specs/architecture/msb-seam.md](../architecture/msb-seam.md). Any known live value that differs from the desired one
fires — enabling recreates to gain guest KVM, disabling recreates to revoke it — while a value that matches keeps.

Until #223 landed, all three compared against an always-empty `cfg.Volumes` and never fired, so a changed `tmp_size`
or `workspace-quota` on an existing VM was silently ignored until an unrelated recreate — behaviour the launcher's own
docs already describe as triggering recreation.
