---
description: 'Design spec for #1109: apply env-only changes live and extra host-mount changes by modifying the existing project VM (stop/start) instead of recreating it, with recreate fallback and correct state.'
read_if: 'Working on #1109 or reconfig.PlanReconfig/ResolveReconfig live env or mount modification: ModifyOptions Env/EnvRemove/Mounts/MountsRemove, ConfigEnv readback, env-only or mount-only decision tiers, daemon restart after env, stop/start boot handling, fingerprint persistence, or attached-client prompts.'
---

# Live env and next-start mount modification (#1109)

Date: 2026-12-19
Status: proposed design — not implemented. **Superseded in part (2026-12-20):** the per-path pending-marker
fields (`PendingDaemonRestart`/`PendingBootSetup`/their tokens) and their write/clear ordering below are replaced by
the single pre-mutation `HomeState.PendingLiveModify` record in
[2026-12-20-live-modify-pending-record.md](2026-12-20-live-modify-pending-record.md); the live env/mount decision and
apply design otherwise stands.

## Intent

microsandbox 0.8.5 added live env modification (`ModifyOptions.Env`/`EnvRemove`) and next-start mount
modification (`ModifyOptions.Mounts`/`MountsRemove`), and the repo now pins 0.8.7. The launcher still puts env and
extra-mount changes into `reconfig.PlanReconfig`'s recreate tier, so changing one env value or one extra bind mount
destroys the project VM and pays a fresh create, image ensure, boot, dockerd startup, and agent-daemon readiness.

This design uses the SDK's modify paths when the change is exclusively env or exclusively extra host mounts, and keeps
the existing recreate path for everything creation-time, every mixed change, and every failed live modify.

## Goals

- A change to only env applies to future commands in the running VM through `Modify` (`PolicyNoRestart`), restarts the
  agent daemon so the harness and its children see the new environment, and does not destroy or create the VM.
- A change to only extra host bind mounts applies through `Modify` (`PolicyRestart` when running), which stops and
  starts the same VM with the new mounts, and does not destroy or create it.
- The launcher's per-`(slug, agent)` env and mount fingerprints in `state.yaml` move only after the corresponding
  modification succeeds, and each applied change records a durable pending follow-up (daemon restart or boot setup)
  that clears only after that follow-up succeeds; a failed modification falls back to the current recreate path
  without leaving stale state.
- Attached clients keep the right warning and prompt: a mount change keeps the recreate keep/quit prompt (it still
  disconnects sessions), while an env change uses the server-restart prompt (it restarts the daemon, not the VM).
- Mixed changes and changes to creation-only settings still recreate.

## Non-goals

- Live secrets, network-policy, published-port, image, tmp-size, workspace-quota, home-volume, root-disk-shrink, or
  nested-virtualization changes. They stay on the recreate path even where the SDK exposes a modify field for them.
- Modifying the managed `/home/dev` (home volume), `/workspace` (workspace bind), or `/tmp` (tmpfs) mounts. Only extra
  configured `mounts:` bind mounts are in scope.
- A configurable sandbox workdir. The launcher sets one fixed `Workdir` (`/workspace`) at creation and has no setting
  that changes it, so there is no launcher workdir change to detect. The SDK's live workdir semantics are the same as
  env if a setting is ever added.
- Restarting dockerd, startup hooks, or arbitrary long-lived jobs for an env change. They are boot-scoped consumers;
  they see the new env at the next VM start.
- Warm start, snapshots, or a new VM lifecycle model; the existing boot and setup paths stay.

## Anti-goals

- Leaving `state.yaml` claiming an env or mount fingerprint was applied when the modify was refused, conflicted, or
  failed.
- Destroying the VM on a successful env-only or mount-only change.
- Falling back to a destructive recreate silently over other attached clients.
- Replacing an env or mount key that the image's Dockerfile `ENV` defines, or removing a secret placeholder.
- Turning a mixed env+mount change into two live operations or a partial apply.

## Constraints

- **SDK contract (0.8.7).** `ModifyOptions.Env`/`EnvRemove` and `Workdir` apply live to *future execs* when the
  sandbox is running with an active configuration snapshot and the guest agent supports exec-default updates. Running
  processes, PID 1, and services keep their old env. Removing a variable live needs guest-agent support. With
  `ModificationPolicyNoRestart` (the default), a plan whose change is `requires restart` or `unsupported` is refused
  before mutation. `ModificationPolicyRestart` stops and starts the same sandbox for restart-required changes (with
  rollback of the saved config on a failed start); on a stopped sandbox it persists for the next start.
- **Mount capability and behavior.** Mount modifications are capability-gated by the SDK's
  `ModifyMountsSupported`; the pinned 0.8.7 native library supports it. `Mounts` is keyed by guest path and replaces
  an existing mount at that path; `MountsRemove` removes by guest path. They take effect on restart/next start, not
  live, and modify refuses sandbox-owned mounts and named-volume creation settings.
- **Env merge.** Creation merges host env under the runner image's `ENV` map with the image winning
  (`vm.buildProjectVMEnv`). `EnvState` fingerprints only the host env (`envsecret.EnvSecrets.Vars`). A live env
  patch must target the effective env (host env under image env) and never remove an image-defined key.
- **Secret placeholders.** Secret entries are separate from `spec.env`; their placeholders are added to the guest's
  boot-time default environment. The runtime protects a secret placeholder when a live env removal targets the same
  key (the persisted `spec.env` key is removed while future execs keep the placeholder), and secrets themselves remain
  creation-time so any secret change recreates anyway.
- **Fingerprints.** `HomeState.EnvState` and `HomeState.MountState` persist content hash + display entries; env values
  are never persisted. `persistConfigHashes` currently runs only on `VMBootCreated`. Live changes need selected
  fingerprint writes without dropping the others.
- **Pending follow-up markers.** A fingerprint write proves the VM config changed, not that its consumers picked it
  up: the live env path writes `EnvState` before `SetUpSandbox` restarts the daemon, and the mount path writes
  `MountState` before reconnecting and running boot setup. `HomeState` therefore carries durable per-`(slug, agent)`
  flags `PendingDaemonRestart` and `PendingBootSetup` plus `PendingDaemonRestartToken` / `PendingBootSetupToken`,
  written set-only in the same `WithHomeState` transaction as the applied fingerprint (or, for a mount-triggered
  reboot, by a set-only marker write as soon as `Modify` returns changed on an active VM, before verification) and
  cleared only after the corresponding step succeeds and provisioning succeeded. Each write stamps a fresh ownership
  token and a clear compares the token it owns, so a superseded launch finishing late cannot erase a newer obligation.
  Each is honored on a later launch only while every fingerprint is current, so a failed provisioning/restart or
  setup/reconnect retries instead of silently leaving the daemon on old env or the VM without its boot setup, while a
  new keep-deferred change is not overridden by an old retry. An env stale-fingerprint no-op on an active daemon VM
  still records `PendingDaemonRestart`; a failed combined mount-state write retries the set-only boot marker, and that
  marker is the one write exempt from "persist nothing on a failed live modify".
- **Boot semantics.** `SetUpSandbox`'s boot pipeline runs startup hooks when `boot.Booted()` or `PendingBootSetup`,
  starts/probes dockerd, and ensures the agent daemon; the in-place daemon-restart branch skips hooks and dockerd,
  consistent with the non-goals. The daemon-restart branch runs only when `restart && !boot.Booted() &&
  !PendingBootSetup`; a durable `PendingBootSetup` takes precedence over the restart early return so a later
  connected launch runs the boot-scoped setup (startup hooks, dockerd, fresh daemon start) even though the VM is
  already active and its fingerprint is current. A VM restarted by a mount modification must therefore report
  `VMBootStarted`, not `VMBootConnected`. `SetUpSandbox` clears the pending markers only after setup completes and
  provisioning succeeded; provisioning failure leaves them set for the next launch.
- **Readback.** Live env comes from a new `ConfigEnv()` reader over the persisted-config JSON envelope. Live mounts
  for the modify decision come from a strict `ConfigMountsStrict()` readback: the existing `ConfigMounts()`
  deliberately skips an unrecognized mount variant, so using it here could miss an unknown extra mount and then
  record a fingerprint for an incomplete view. Strict mode reports any unknown entry as an error; the mount patch
  path rejects the check before computing a patch or recording a fingerprint, while retaining the managed-target
  ignore (`/home/dev`, `/workspace`, `/tmp`) and bind-only handling. The handle's captured config snapshot is not
  refreshed by a modify, so the apply path must not reuse a stale snapshot to verify the result.
- **Locking.** Create/destroy and the live decision's teardown run under the exclusive per-`(slug, agent)` lock
  (`ensure-vm.lock`); reconnect/start runs under its shared lock. A live modify mutates the VM's config (and a mount
  modify stops/starts it), so it belongs under the exclusive lock. Client lease acquisition takes the same project-VM
  lock shared while the lease is created and locked, so no client can acquire a lease and attach between an exclusive
  holder's active-client check and its mutation. Every destructive guard and the mount restart re-check use an
  error-returning `state.CountActiveClientsChecked` and fail closed (defer) when the count is incomplete; a fallback
  recreate re-checks immediately before destroying the existing VM, because clients can attach after the plan was
  resolved outside the lock. A non-empty mount modify also re-checks active clients under the apply lock before calling
  `Modify`, deferring if a client attached after planning.

## Current state

`PrepareSandbox` reads live VM facts once, plans with `reconfig.PlanReconfig`, and resolves the plan with
`reconfig.ResolveReconfig` against the attached-client count. Today:

- every `flags.Env.Changed` and `flags.Mounts.Changed` calls `addRecreate`;
- `persistConfigHashes` writes all four fingerprints only when `EnsureProjectVM` returns `VMBootCreated`;
- `reconfigChange` shows env/mount changes in the recreate warning or keep/quit prompt; a second client's env change
  currently gets the recreate prompt.

## Approaches considered

1. **Adopt every SDK modify field (secrets, network, ports, mounts, env) at once.** Rejected: creation-time settings
   have prerequisites and cross-field validation outside this issue's acceptance, and mixing them would enlarge the
   risk surface. Only env and extra mounts are selected here.
2. **Env: `ModificationPolicyRestart` (restart the VM) vs live `PolicyNoRestart` + daemon restart.** The live path is
   chosen: it reaches future execs without rebooting the VM and restarts only the agent daemon. The tradeoff is that
   running processes, dockerd, and boot-only startup hooks keep the old env until the next boot; those consumers are
   documented and unchanged. The fallback recreate covers an older guest agent or a VMM whose live exec defaults are
   unavailable.
3. **Mounts: SDK `PolicyRestart` stop/start vs `NextStart` plus launcher `Stop`/`ConnectOrStart` vs recreate.** SDK
   `PolicyRestart` is chosen: one call owns the stop, config persistence, start, named-volume/disk locks, and
   rollback of the previous config when the new start fails. A launcher-managed stop/start would duplicate that
   lifecycle outside the SDK and race its locks. It is cheaper than recreate in practice in that it skips destroy,
   create, and image ensure, and it preserves the VM's root disk (installed packages, docker's data root, `/var/tmp`
   cache); it still pays one VM boot. Preserving the root disk is a deliberate behavior change from today's recreate
   and must be documented.
4. **Fingerprint ordering: persist before modify vs modify then persist.** Modify then persist is chosen. Before
   persisting, the live patch must have succeeded and the persisted config must be confirmed (or accepted from the
   successful modify result); any failure or refusal writes nothing and the caller follows the recreate path, whose
   `VMBootCreated` write records all desired fingerprints. A post-modify state write failure warns and leaves the old
   fingerprint, so the next run detects the change again, re-applies idempotently (a no-op when the SDK config already
   matches), and retries the write.

## Decision rules

`PlanReconfig` computes the recreation tier first, without treating env or mounts as recreation triggers by
themselves:

| Change set (no other recreate trigger) | Action |
|---|---|
| Env only (with or without an agent-config change) | Live env modify; daemon restart when the VM stays running |
| Extra mounts only (with or without an agent-config change) | Live mount modify; stop/start (or next-start persist if stopped), then boot setup; a daemon agent-config change keeps its restart intent for an empty mount delta but is not separately prompted |
| Env and extra mounts both changed | Recreate |
| Agent config only | Existing daemon-restart / daemonless path unchanged |

Any existing recreate trigger still wins and folds live-eligible changes into the recreate: image, `/tmp` size,
`/workspace` quota, home volume, root-disk shrink or unknown size, nested-virt, memory above boot maximum, published
ports, network policy, secrets, and an unreadable VM config. A mixed env+mount change is treated as a recreate change
because the mount path already reboots the VM (making the live env path redundant) and the two apply mechanisms should
not be composed.

The recreate change list keeps today's folding rules: env, secret, and agent-config lines fold into a rebuild, while
the mount diff is shown. A mixed env+mount recreate shows the mount diff that forces the restart and the rebuild
warning keeps the folded env/agent-config behavior.

### Plan and apply state

`reconfig.Plan` and `reconfig.ResolveReconfig`'s `ApplyActions` gain live intents next to `Recreate` and `Restart`
(for example `ModifyEnv` and `ModifyMounts`, mutually exclusive with each other). The resolved decision carries the
intent through `prepare.reconfigDecision` into the ensure-vm stage. Env modifies run under `PolicyNoRestart`; mount
modifies run under `PolicyRestart`. The existing resource `Modify` path (`vm.reconcileResourceConfig`) stays separate
and runs on the normal connect path as today.

## Env live modify

- **Trigger:** `EnvState` hash differs from the desired host env and no recreate trigger or mount change is present.
- **Patch:** compute the desired effective env as image `ENV` over host env (the same merge as `buildProjectVMEnv`).
  Read the live persisted env with the new `ConfigEnv()` readback. Set `Env` to every desired effective key whose
  live value differs or is absent; set `EnvRemove` to every live env key absent from the desired effective env. This
  keeps image-defined keys (they are in the effective env), preserves secret placeholders (they are not in
  `spec.env`, and the runtime also converts a matching removal into the placeholder assignment), and removes deleted
  host keys. If the live env readback fails or is unavailable, skip the live path and fall back to recreate.
- **Apply:** call `Modify` with `PolicyNoRestart`. When running with a usable active snapshot, the SDK updates exec
  defaults live and persists the new saved/active config. Refusals (`requires restart`, `unsupported`, missing active
  snapshot, older guest agent for removals) come back before mutation and take the recreate fallback.
- **Daemon restart:** if the VM was active at the fresh read (`msb.IsSandboxActive`) and stays
  connected (`boot == VMBootConnected`) and the agent has a daemon, set the restart path and persist
  `HomeState.PendingDaemonRestart` together with `EnvState` (and a fresh ownership token) before setup, so
  `SetUpSandbox` restarts the agent daemon after provisioning and its detached launch inherits the new exec defaults.
  A stale-fingerprint no-op where the live env already matches still records `PendingDaemonRestart` on an active
  daemon VM, because the no-op may be the retry after a modify whose state write failed; that launch then restarts
  the daemon and clears the marker it wrote. Clear `PendingDaemonRestart` only
  after the daemon restart succeeds and only when the persisted token still matches this launch's token; a failed
  provisioning/restart leaves the marker set, so the next launch schedules the restart again even though `EnvState`
  already matches. If the VM was stopped and this run boots it (`VMBootStarted`), `SetUpSandbox`'s boot path starts
  the daemon fresh with the new env and no extra restart is needed (a stale pending-restart marker is cleared after
  the fresh daemon starts). For a daemonless agent there is no server to restart and no pending-restart marker is
  written; the env applies to future commands.
- **Consumers settled:** the agent server and its child processes (restarted daemon), newly attached shells/execs
  (future execs see the new defaults), and any new detached job started after the update. Provisioned files are
  written from host config and do not interpolate sandbox env. Startup hooks run only on boot, so an env-only live
  change does not rerun them; dockerd and already-running detached jobs keep their boot-time env. A later stop/start
  boots them with the saved new env. This is the accepted limit of avoiding the VM reboot.
- **Success:** persist only `EnvState` (and `PendingDaemonRestart` with its ownership token when a daemon restart is
  owed) to `state.yaml` under the exclusive project-VM lock, preserving other fields; no secret/network/mount
  fingerprint is rewritten. A `PendingDaemonRestart` outlives the run until a successful daemon restart (or a fresh
  boot that starts the daemon with the new env) clears it with the matching token.

### Workdir

There is no launcher workdir setting: creation writes the fixed `Workdir: defaultTargetDir` (`/workspace`), and
`--worktree`/`--dir` change the attach target, not the sandbox default workdir. Therefore no workdir change reaches
`PlanReconfig`. The SDK's `ModifyOptions.Workdir` stays classified `notModeled` with the fixed-workdir reason; if a
mutable workdir setting is added later it joins this same live tier with its own fingerprint.

## Extra-mount live modify

- **Trigger:** `MountState` hash differs from the desired extra bind mounts and no recreate trigger, env change, or
  unresolvable readback is present.
- **Patch:** read live mounts with the strict `ConfigMountsStrict()` readback, ignore the managed targets
  (`/home/dev`, `/workspace`, `/tmp`), and require every extra live mount to be a bind mount. Strict mode must report
  any unknown mount variant as an error instead of skipping it (as `ConfigMounts()` does for its other consumers), so
  an unknown extra entry cannot be silently dropped from the comparison or from a fingerprint write. Build desired
  entries with `msb.Mount.Bind(source, MountOptions{Readonly: readonly})` from the already-resolved `opts.Mounts`
  (canonical source, validated target). Set `Mounts[target]` for every desired target missing or differing in
  source/access; set `MountsRemove` for every live extra target no longer desired. If the strict readback fails or
  reports an unknown entry, an extra live mount is not a bind, or the delta cannot be computed, reject the live check
  before computing a patch or recording a fingerprint and fall back to recreate rather than guessing removals. An
  empty delta with a stale fingerprint still takes the live success path with no SDK call, so the next run self-heals
  the fingerprint.
- **Apply:** with a non-empty delta, first re-check attached clients under the exclusive apply lock using the
  error-returning checked count; any attached client or incomplete count defers without mutating the VM or writing
  state. Call `Modify` with `PolicyRestart`. On an active VM (`msb.IsSandboxActive`) the SDK stops it, persists the mount patch, and starts
  the same VM (rolling back and restarting the previous config if the new start fails). On a stopped VM the change is
  persisted for the next start. As soon as `Modify` returns changed on an active VM, perform a set-only
  `PendingBootSetup` marker write (fresh ownership token, `MountState` untouched) before post-modify verification, so
  a verification failure or later deferral cannot lose the boot obligation.
- **Boot handling:** a successful non-empty mount modify that restarted an active VM, or a stopped VM that this run
  then starts with `ConnectOrStart`, returns `VMBootStarted` from the ensure path so `SetUpSandbox` runs the startup
  hooks, starts dockerd, and ensures the agent daemon with the new mounts visible. An empty delta uses the normal
  connect/start boot result. Because that boot setup runs after the mount transaction, the mount path persists
  `HomeState.PendingBootSetup` (with `MountState` and a fresh token) before reconnecting; the marker survives a failed
  reconnect or setup, is honored by the next launch even when the VM is already active and `MountState` is current
  (running the startup hooks, dockerd, and daemon setup), and is cleared only after setup completes with the matching
  token. If the combined `MountState` write fails after the VM restarted, the warning-on-error behavior continues,
  the in-memory launch still owes boot setup, and the set-only boot marker write is retried so the obligation
  survives a reconnect failure too.
- **Success:** persist only `MountState` plus the `PendingBootSetup` marker and token to `state.yaml` under the
  exclusive lock; `PendingBootSetup` stays set until the boot-scoped setup completes, not merely until reconnect. The
  early set-only marker is exempt from the "persist nothing on a failed live modify" rule because the VM already
  rebooted. A fallback recreate persists all fingerprints through the existing `VMBootCreated` path and clears a
  pending boot-setup marker with the owned token after its setup completes.

## Prompts, visibility, and fallback

| Action | Alone | Other clients attached |
|---|---|---|
| Recreate | Warning listing changes, action "rebuilding the project VM" | Recreate keep/quit prompt (unchanged) |
| Live mount modify | Warning listing changes, action "restarting the project VM" (wording changes from rebuilding) | Same keep/quit recreate prompt, with "restarting the project VM" wording; keep defers without modifying |
| Live env modify (daemon agent) | Warning listing changes, action "restarting the agent daemon" | Server-restart prompt (keep server / quit / restart server) on the existing prompt tier; keep defers without modifying |
| Live env modify (daemonless agent) | Change is visible in the warning; no daemon restart | No server to disrupt; the future-exec update applies without a server-restart prompt |

A `keep` decision must skip the live modify as well as the restart; the decision is resolved before any mutation, and a
persisted `PendingDaemonRestart` is honored only while every fingerprint is current so it cannot override a
keep-deferred change.
Prompt option ordering and defaults stay unchanged.

**Fallback.** Any live modify error — SDK error, capability refusal, plan conflict, `requires restart`/`unsupported`
refusal, failed stop/start with or without SDK rollback, or failed post-modify verification — is logged as a warning
and falls back to the existing recreate path. The fallback must not silently destroy a VM with attached clients:
when the plan was authorized only for a server restart (env path with other clients attached, after the user chose
Restart server) the failed modify defers with a warning and leaves fingerprints unchanged, so the next launch
detects and retries the change. With no other client attached, or under a plan already resolved through the
recreate/keep-quit prompt (mount path only applies alone), the fallback runs the normal recreate flow after the
fresh-client re-check below; the "recreating the project VM" warning is emitted only after that re-check finds zero
clients, immediately before destruction, so a deferred fallback never shows a recreate warning.

Attached clients are re-checked under the exclusive project-VM lock that actually guards the fallback destroy,
including the alone-path fallback: after a failed live modify returns its fallback outcome, `EnsureProjectVM` releases
the live-modify lock, runs `EnsureInstalled`, reacquires the exclusive recreate lock, and — immediately before
`destroyProjectVMHandle`, inside that recreate block — takes a fresh `state.CountActiveClientsChecked` count. The count
is deliberately not taken under the earlier live-modify lock, because a client can attach in the gap before the destroy
lock; client lease acquisition takes the same project-VM lock shared, so once the exclusive lock is held no client can
acquire a lease and attach between this count and the destroy. An incomplete count fails closed. If any client is
attached or the count is incomplete, the fallback does not destroy the VM; under that same recreate lock it warns,
defers the change, calls `OnLiveModifyDeferred` to clear any pending restart action, connects/starts the existing VM
as for a server-restart deferral, leaves fingerprints unchanged and writes no new marker (the early set-only boot marker may already be set), and lets the next launch retry.

Fallback recreate is never preceded by a fingerprint write or a new pending marker (except the set-only mount boot
marker recorded when the VM already rebooted); if the recreate itself fails, the old fingerprints remain and the next
run detects the change again. Successful recreate records all desired fingerprints as today.

## Locking and state write

- The live apply (readback, patch computation, mount client re-check, `Modify` call, early boot-marker write if
  needed, verification, selected fingerprint and pending-marker write) runs in the ensure-vm stage under the exclusive
  per-`(slug, agent)` lock. Concurrent launches serialize instead of racing two modifies or a modify against
  recreate/prune.
- Before a non-empty mount `Modify`, the exclusive apply-lock holder re-checks `state.CountActiveClientsChecked` and
  defers on any attached client or count error. Before a fallback recreate destroys the existing VM, the exclusive
  recreate lock holder re-reads the checked count inside the recreate block, immediately before
  `destroyProjectVMHandle`, and defers under that lock (calling `OnLiveModifyDeferred`) if the count is incomplete or
  non-zero, leaving fingerprints unchanged and writing no new marker. Client lease acquisition takes the same project-VM lock
  shared, so a new lease cannot appear between either check and its mutation. The earlier live-modify lock is
  released before the recreate lock is acquired, so the re-check lives with the destroy, not the modify attempt; the
  plan-time count is authorization for the prompt only, never for the destroy.
- Because reconfig planning reads live state before the lock, the apply step confirms the patch against current
  persisted config readback under the lock or verifies the post-modify readback matches the desired setting. A
  mismatch or read failure is treated as a modify failure and follows the fallback rule; the launcher must not
  record a fingerprint for a state it could not verify.
- Selected fingerprint writes go through `state.WithHomeState`, updating only `EnvState` or `MountState` (and the
  matching pending marker) and preserving home volume, image digest, and every other fingerprint and field.
  `persistConfigHashes` remains the create/recreate writer. `vm.SetUpSandbox` clears the pending markers in
  separate `state.WithHomeState` transactions only after the daemon restart or boot-scoped setup they name succeeds.

## SDK seam changes

- `msb.ModifyOptions` gains `Env map[string]string`, `EnvRemove []string`, `Mounts map[string]MountConfig`, and
  `MountsRemove []string`; `translate.go` projects them through `msbSdk.ModifyOptions` and moves those fields from
  `modifyNotModeled` to `modifyProjected`. `Workdir` stays not modeled with the fixed-workdir reason.
- `msb.SandboxConfigReader` gains `ConfigEnv() (map[string]string, error)` (or equivalent readback) decoding
  `spec.env` from the same persisted-config inspection envelope as `ConfigMounts()`/`ConfigPorts()`, and a strict
  mount readback (`ConfigMountsStrict()`, backed by `ParseConfigMountsStrict`) that returns an error on any
  unrecognized mount variant instead of skipping it; the existing lenient `ConfigMounts()`/`ParseConfigMounts`
  contract stays for its degrade-tolerant consumers. The test mock and the reflection/alias drift tests are updated
  with both. Keep the observed `Config()` model free of env values.
- The apply helper owns the policy (`NoRestart` for env, `Restart` for mounts) and treats any returned plan conflicts
  or `requires restart` refusal as modify failure. No SDK enum crosses the seam; the existing launcher modifications
  policy strings cover both policies.

## Failure and edge cases

- **Older guest agent / no active snapshot:** env live plan is `requires restart`; `PolicyNoRestart` refuses before
  mutation; fallback recreate applies.
- **Capability gate / runtime error / stop or start failure:** fallback recreate; SDK rollback is best-effort and the
  recreate destroys/recreates the existing handle rather than adopting a replacement.
- **Fingerprint write fails after a successful modify:** warn; next run re-detects, the modify is a no-op/full-state
  match (mount delta empty skips the stop/start; env patch empty), and the write is retried. No recreate. The env
  stale no-op records `PendingDaemonRestart` on an active daemon VM, and a failed combined mount write retries the
  set-only boot marker, so neither obligation is lost if the retry's own setup or reconnect then fails.
- **Provisioning or daemon restart fails after env modify:** `EnvState` already matches, so the durable
  `PendingDaemonRestart` marker keeps the restart owed; the next launch retries the restart even with no fingerprint
  change and clears the marker only after success and only with its ownership token. A daemonless agent never sets it,
  and a fresh boot that starts the daemon with the new env does not need it and clears any stale marker after the
  fresh start succeeds.
- **Reconnect or boot setup fails after mount modify:** the set-only `PendingBootSetup` marker (and `MountState` once
  verified) is durable before reconnect; a failed `resolveExistingVM` or setup leaves the marker set, so the next
  launch runs the boot-scoped setup (startup hooks, dockerd, daemon) even when the VM is running and its fingerprint
  matches, and clears the marker only after setup completes with its ownership token.
- **Second launch supersedes a pending marker:** a later launch applies another env or mount change and stamps a new
  owner token before an earlier launch finishes setup; the earlier launch's clear compares tokens and leaves the newer
  marker set, so a failed newer restart/setup still retries.
- **Mount restart races an attaching client:** a client lease acquired after planning makes the mount re-check defer
  without stopping the VM; lease acquisition shares the project-VM lock, so no lease can appear between the re-check
  and `Modify`.
- **Unknown mount entry in live readback:** the strict `ConfigMountsStrict()` readback errors instead of skipping;
  the live mount check is rejected before patch computation or fingerprint/marker write and falls back (subject to
  the attached-client re-check).
- **Second client races the live read:** exclusive lock plus current readback/verification prevents recording a
  fingerprint for a state that is not present; conflict falls back. The fallback itself re-checks attached clients
  under the exclusive lock before destroying the existing VM and defers with state unchanged if one is attached.
- **Mount source disappeared before apply:** mount validation already runs on the host; if the SDK/runtime still
  refuses it, fallback recreate fails visibly rather than leaving state claiming the mount.
- **`MSB_`-reserved or malformed env key:** SDK conflict/error; fallback recreate surfaces the config error.
- **Image `ENV` and host env share a key:** image wins in the desired effective env; a host-only value change under an
  image-defined key is a no-op at runtime and the fingerprint still records the new host state (matching what a
  recreate would bake).
- **Secret placeholder key removed from host env:** the patch removes the host env key; the runtime preserves a
  secret placeholder for the same key (and any secret change recreates anyway).

## Test and documentation plan

- **`internal/sandbox/reconfig` unit tests:** decision matrix (env-only, mount-only, mixed, every recreate trigger,
  agent-config combinations), change-list labels/details and alone-warning wording, attached-client prompt selection
  and keep/restart/quit behavior, daemonless env behavior, fallback eligibility.
- **`internal/sandbox/msb` unit tests:** `ModifyOptions` projection and drift-register move; `ConfigEnv` decode and
  readback; strict `ConfigMountsStrict` reporting unknown variants while lenient `ConfigMounts` keeps skipping;
  mock handle recording `ModifiedOptions`; capability/conflict/unsupported errors.
- **`internal/sandbox/prepare` and `internal/sandbox/vm` flow tests:** running VM env-only calls `Modify` with
  `NoRestart`, no destroy/create, and restarts the daemon; stopped VM env-only persists then boots without extra
  restart; running mount-only calls `Modify` with `Restart` for add/replace/remove and no destroy/create, then runs
  boot setup (`VMBootStarted`, hooks/dockerd/daemon); stopped mount-only persists then boots; mixed and
  recreate-tier changes still destroy/create; modify failure falls back (alone) or defers (attached env), never writes
  a fingerprint before success; fallback re-checks attached clients under the lock and defers (state unchanged) when
  one attached after planning; strict mount readback error rejects the live check before writing state; a failed
  reconnect/setup after mount modify leaves `PendingBootSetup` and the next launch runs hooks even when connected;
  a failed daemon restart after env modify leaves `PendingDaemonRestart` and the next launch retries it; a stale env
  no-op after a failed state write records the pending restart and keeps retrying after a failed restart; a boot-scoped
  provisioning failure leaves both pending markers set; a persisted `PendingDaemonRestart` does not override a
  keep-deferred new env/mount change;
  a mount client re-check defers on an attached client or count error; an incomplete active-client count fails closed
  before fallback recreate and lease acquisition is blocked by the exclusive lock; the set-only boot marker is written
  before post-modify verification, survives a combined state-write failure, and ownership tokens prevent an older
  setup from clearing a newer marker; managed targets never appear in the patch; image-defined env keys are never
  removed.
- **Real runtime (`msb`-tagged) tests:** live env `Modify` updates a future exec's env; mount `Modify` stop/start
  exposes added/replaced mounts, removes dropped mounts, and preserves the VM's root-disk state and home volume;
  live env removal of a host key shared with a secret keeps the guest placeholder; a refused modification leaves
  config and future exec env unchanged. Run through `make test-msb` where host KVM is available.
- **Docs/spec updates when the change lands:** `docs/configuration/launcher.md` resource table (`env` live modify +
  daemon restart and boot-consumer caveat; `mounts` stop/start modify and root-disk preservation; mixed still
  recreates), `docs/configuration/mounts.md` (no longer recreates; restart, hooks rerun, root disk preserved),
  `docs/configuration/launcher.md` attached-client prompt wording, and durable clauses folded into
  `.operator-shared/specs/vm/reconfig-decision.md` (`state-model.md` for the pending markers, `lifecycle.md` for the
  setup clear, and `live-mount-readback.md` for `ConfigEnv` and strict mount readback). Add a changelog fragment when
  implemented; no user-facing doc claims live behavior until the code lands.

## Acceptance mapping

- Changing only env or workdir restarts the daemon and does not destroy the VM: env live path; workdir has no launcher
  setting today and is documented as such.
- Changing only extra host mounts stops and starts the VM without destroying it: mount `Modify` with `PolicyRestart`
  (or persist + start when stopped).
- A mixed change still recreates: env+mount and any recreate-tier setting keep the recreate path.
- Fingerprints and attached-client warning stay correct, and a failed modify falls back to recreate instead of
  leaving stale state: selected fingerprint persistence only after success, pending daemon-restart and boot-setup
  markers cleared only after success, prompt wording/keep behavior per action, fallback recreate with a fresh
  attached-client re-check under the lock.
