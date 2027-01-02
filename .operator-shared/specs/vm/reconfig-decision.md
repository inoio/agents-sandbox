---
description: 'Contract for the per-startup project-VM reconfiguration decision: fingerprint-backed change detection, the recreate, daemon-restart, live-env, and extra-mount tiers, the learn-mode recording end (the `learn_recording` state marker and the one-line rebuild message), change visibility and attached-client prompts, the pre-mutation PendingLiveModify record and verified-fingerprint commit, the fingerprint-preservation invariant, and the per-project creation lock.'
read_if: 'Changing readLiveProjectVM/resolveReconfigDecision/applyReconfigHomeAction/PlanReconfig/ResolveReconfig, live env or extra-mount modification (vm.applyLiveModify, ConfigEnv, ConfigMountsStrict, prompts/warnings), HomeState.PendingLiveModify or begin/completePendingLiveModify, the env/secret/network/mount fingerprints or their display entries, the learn-mode recording end (`learn_recording`, `RunOptions.NetworkRecording`/`NetworkBase`, the one-line rebuild message), nested-virt or size/quota/home recreate triggers, the ensure-vm.lock scope, whether a background image rebuild changes recreate/restart, or diagnosing a spurious VM rebuild, "network policy changed" prompt, or missing startup hooks/dockerd after a daemon-restart plan.'
---

# Project-VM reconfiguration decision

`PrepareSandbox` calls `resolveReconfigDecision` (`internal/sandbox/prepare/reconfig.go`) once per startup to choose between
recreating the project VM, restarting the agent daemon, applying a live env or extra-mount modification, or doing
nothing. It returns a named `reconfigDecision`
(`Recreate`/`Restart`/`ModifyEnv`/`ModifyMounts`/`FallbackRecreate`/`HomeAction`/`ServeHostPort`/`ServePortDeferred`)
instead of a positional tuple; the home-volume action it resolves is applied separately by `applyReconfigHomeAction` in
`ensure-vm`, under the exclusive project lock after the recreate's attached-client check, keeping plan resolution free
of home-volume side effects. The decision is computed by `reconfig.PlanReconfig` and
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

The host env and secret files are loaded once per launch (`envsecret.LoadEnvAndSecrets`, called in
`prepare.loadEnvFingerprints`) while the per-slug `learn-apply.lock` is held: `loadEnvFingerprints` acquires it around
the load and fingerprint derivation, failing closed if it cannot, and releases it before image disposition and VM work.
`PlanImage` runs before `EnsureHome` and may build an image before the lock is acquired. `envsecret.LoadEnvAndSecrets`
does not acquire the lock itself: `PrepareSandbox`'s earlier secret YAML validation (`envsecret.ValidateSecretFiles`)
and `PreviewSandbox`'s env-and-secret read (`previewSecrets`) are unlocked. The one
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

Fingerprints are written by `persistConfigHashes` through `vm.ProjectVMCreation.OnVMCreated`, which
`createOrAttachAfterLock` invokes inside the exclusive project lock immediately after `createProjectVM` succeeds, while
the lock is still held and before `EnsureProjectVM` returns. It runs only for an actual creation or recreation, never
for connecting to or starting an existing VM; that transaction writes all desired fingerprints and clears any pending
live-modify record because a fresh VM boots and runs fresh setup instead of resuming a live mutation. The project lock
excludes live-modify writers, so the fresh-fingerprint write cannot erase a newer pending record installed by another
launch. Every other `HomeState` rewrite carries the fingerprints forward unchanged.

A live env or extra-mount modification is an obligation-first flow built on one durable pre-mutation record,
`HomeState.PendingLiveModify` (`state.PendingLiveModifyState`: `Kind` `env`|`mount` + ownership `Token`):

- **Pre-mutation record.** `prepare.beginPendingLiveModify` writes the record with a fresh ownership token under the
  home lock before any live `Modify` or owed follow-up runs, leaving fingerprints untouched. An unfinished record of
  the opposite kind is rejected fail-closed by the transaction, leaving the existing record and every fingerprint
  untouched; the live action then follows the fallback/defer rule without mutating the VM. A failed (or missing-state)
  record write also aborts before touching the VM through the fallback/defer rule; it never warns and continues. The
  record is also written for a stale-fingerprint no-op that still owes a daemon restart or boot setup, and a later
  launch resuming an existing record of the same kind mints its own fresh token before acting.
- **Fingerprints are the last fully committed state.** The live apply verifies the persisted live config but does not
  write the new fingerprint. After verification, `vm.SetUpSandbox` checks `LiveModifyPending.StillOwner` (wired by
  `prepare` to `ownsPendingLiveModify`) at setup entry, under the project VM lock before provisioning for a run that
  did not boot the VM, and again before the Docker/ready hook phases and each in-place or forced daemon restart: only a
  persisted `HomeState.PendingLiveModify` matching this launch's kind and token keeps ownership. A replaced/completed
  record, a read error, or a missing check fails closed and skips the gated restart, later pending-record follow-up
  phases, completion/commit, and any home-file or boot-setup marker write for a superseded connected run. The
  replacement-ownership rule and its startup-phase hook ordering are in [lifecycle.md](lifecycle.md#cross-stage-authorities).
  While ownership holds, `vm.SetUpSandbox` runs the follow-up (agent daemon restart for env; boot-scoped setup —
  startup hooks, dockerd, docker hooks, daemon, ready hooks — for mounts, and a missing guest boot-setup marker in
  `/tmp` makes a connected run boot-scoped too) and only after the follow-up succeeds, the parent context remained
  active (a canceled ready hook returns `ctx.Err()`), and provisioning succeeded does the completion callback commit the
  matching kind's verified fingerprint and clear the record in one token-checked `state.WithHomeState` transaction; a
  boot-scoped run that provisioned writes the boot-setup marker after the ready hooks. Only the matching kind's
  fingerprint is written; a stale token or mismatched kind changes
  nothing, so a superseded launch cannot clear a newer record or overwrite its fingerprint. A daemonless env change on
  a connected VM has no daemon follow-up and commits once verification succeeds. A failed `Modify`, verification
  failure, follow-up failure, or failed provisioning leaves the record and the previous verified fingerprints in place
  for the next launch when the change is deferred or fallback recreation does not succeed (a failed boot-scoped
  provisioning aborts before the pipeline, preserves the pending obligation, and writes no new marker — the marker
  stays missing if it was already missing); a successful fallback recreation
  writes all desired fingerprints and clears the pending record under the exclusive project lock (`OnVMCreated`).
- **Planning honors the record independent of fingerprint equality.** `resolveReconfigDecision` treats
  `PendingLiveModify.Kind == env` (or `mount`) as an env (or mount) change even when the persisted fingerprint already
  matches desired, covering a reverted host config after a failed state save and crash resumption. An env record flows
  through the normal `ModifyEnv` planning and attached-client prompts (there is no separate daemon-restart retry tier);
  a daemon agent still sets `RestartDaemons`, and a keep decision defers the action while leaving the record in place.
- **Resuming a matching live config still performs the owed follow-up.** The planner reads live env/mounts during the
  live apply anyway. When the live config already matches desired, an active daemon env action still schedules the
  daemon restart, and a mount action with a pending mount record still chooses boot-scoped setup; both then commit the
  verified fingerprint and clear the record. A stale-fingerprint env no-op on a daemon VM still owes the daemon
  restart and defers the commit; a connected daemonless env no-op or an already-connected mount no-op with no pending
  record has no follow-up and commits immediately.

## Fresh-home recreate trigger

`ensure-image` commits and prefills a deferred fresh home volume (`commitPendingFreshHome`) before `plan-reconfig` runs, so the home volume name the decision compares is final (`specs/vm/lifecycle.md`). When the live VM already mounts a different home volume, `PlanReconfig` (`homeVolumeChange`) records a recreate with the home-volume change: a migration or reset points state at a new volume, which the running VM cannot adopt in place. When the live VM mounts no home volume there is no trigger. Home-volume recreate decisions follow the configuration and home rules below.

A background image rebuild never changes the recreate/restart decision. `resolveReconfigDecision` plans against the run image actually started: a `background` or per-run `keep` disposition keeps the current image, so any recreate/restart or home-volume action the desired configuration requires applies on the current image this run (including a stopped or absent VM started/recreated on it), and only the image build/adoption is deferred to a later start that recreates the VM.

## Under-lock recreate client deferral

`vm.recreateHeldVM` calls `state.CountActiveClientsChecked` under the exclusive project-VM lock for every recreate,
including an ordinary config-change recreate and a live-modify fallback. Because client lease acquisition takes the same
lock shared, no lease can appear between the count and the destroy/create. Any attached client or incomplete count fails
closed and keeps the current VM:

- a live-modify fallback uses its existing deferral warning and `OnLiveModifyDeferred`;
- an ordinary recreate resolves the held existing VM without destroying it, calls `ProjectVMCreation.OnRecreateDeferred`
  to reconcile the run's plan to the kept VM (`Recreate` cleared, `HomeAction` cleared, `serveHostPort` reset to the
  existing binding, `ServePortDeferred` recomputed), and warns `project VM config change deferred: <n> active client(s)
  attached before recreate; keeping the current VM and deferring the change` (or `cannot confirm no active clients`).

When a VM is kept (connected, started, or a deferred recreate), `prepare.ensureVMStage` records its readable named home
mount separately from the persisted home volume; the returned `Session.HomeVolume` reports that mounted volume so the
host opener and notification watchers follow the running VM, while persisted state and learning-retirement checks keep
using the persisted home volume so the next launch completes an interrupted replacement.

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

## Learn-mode recording end (#1836)

A VM created for a learning session is marked in the persisted state (`HomeState.LearnRecording`, schema 12): the
creation fingerprint writes (`desiredFingerprints`, seeded with the home volume and persisted by `persistConfigHashes`)
set the marker for a recording creation and clear it for any other. Its network state fingerprints the observation
overlay the VM is created with (`NetworkRecording` on the run options, set by `session.Run` when the channel is live),
while the recorded entries describe the user policy the overlay was applied to (`RunOptions.NetworkBase`) — the
overlay's recording proxy and its CA are launcher-owned and no user setting names them, so the recorded entries are
what a later run's change list compares against.

With the marker set, a network recreate whose recorded entries match the entries this run wants is **the recording
end**, not a user-visible change: the plan sets `Recreate` and `RecordingEnded` and adds no change of its own. The
recording-end rebuild would otherwise fold its fingerprinted tiers silently, so it lists their changes instead: a
secret, env, or agent-config change beside the end becomes a change entry (without the live-modify or restart request
any other recreate suppresses), and `RecordingEnded` survives only when no other change joined the recreate (one of
those tier changes, another recreate trigger, live-modify folding, or a forced unreadable-config recreate lift it). The resolution then replaces the change list with one line —
`Rebuilding the project VM (learn mode recording ended)` — alone as a warning and in the keep/quit question asked while
another client is attached; the plan-time desired side still describes the overlay itself, so a starting learning run
and a second learning run keep listing the temporary observation settings (the marker is read, never guessed from the
proxy address). Other changes beside the recording end (a saved `egress-allow` lock, for example) are listed under the
network policy heading as today, with their entry diff and no proxy line the recorded entries never carried; only when
the configured entries are equal but something else made the fingerprint differ does the note (`emitted rules
changed (no configured entry differs)`) name it. A proxy from `network.proxy` is listed as always. A state without the
marker, or entries never recorded, lists as before; a VM state without the marker keeps working: nothing reads the
marker's default.

A recording-only recreate is suppressed while the learn owner lock is held and at least one client is attached. A
concurrent shell attach then neither reports the recording as ended nor proposes a recording-only rebuild. Other
recreate triggers and network-entry differences remain visible.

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
follows the fallback rule before any record write. It sets `ModifyOptions.Env` to every desired effective key whose live
value differs or is absent, and sorted `ModifyOptions.EnvRemove` to every live key absent from the desired effective
env. Image-defined keys stay because they are part of the effective env; secret placeholders are not part of `spec.env`
and the runtime also protects a removal targeting a placeholder. It writes the fresh pending env record before any
`Modify` or owed follow-up; a record-write failure follows the fallback rule without mutating the VM. It calls `Modify`
with `ModificationPolicyNoRestart` when the live delta is non-empty, treats any error or non-empty plan conflicts as
failure, re-resolves the same VM identity, and requires `ConfigEnv()` equal to the desired effective env via
`maps.Equal`. The env action schedules a daemon restart for a daemon agent whether or not the live delta was non-empty.
Only a connected daemonless env change commits the verified fingerprint and clears the record immediately; a daemon VM
(regardless of its captured status) or a booted/restarted VM leaves the record for `SetUpSandbox` to complete after the
daemon restart or boot pipeline succeeds, and only while the parent context is active (a boot-scoped provisioning
failure aborts before the pipeline and leaves the record and old fingerprint set; an in-place restart provisioning
failure also leaves the record and old fingerprint set). Running processes, startup hooks, dockerd, and existing
detached jobs keep their old environment.
`Workdir` stays `notModeled` at the fixed `/workspace` because the launcher has no setting that changes it.

**Mount apply.** `vm.applyLiveMounts` reads live mounts through the strict `ConfigMountsStrict()` and ignores the
managed targets `/home/dev`, `/workspace`, and `/tmp`; an unknown mount variant is an error that rejects the live
check before any patch or record write. Every other live mount must be a bind; a readback failure or non-bind extra
mount follows the fallback rule. `ModifyOptions.Mounts` replaces desired bind targets that are missing or differ in
source, readonly, or the launcher-expressible bind flags; unset launcher defaults compare equal to the runtime's
persisted concrete defaults (`stat_virtualization` `strict`, `host_permissions` `private`), while real differences such
as `relaxed` or `mirror` still replace the mount. Sorted `MountsRemove` removes extra live binds no longer desired.
Before calling `Modify` for a non-empty delta, the apply path re-checks attached clients with
`state.CountActiveClientsChecked` under the exclusive apply lock and defers without mutating the VM or state on any
attached client or an incomplete count (client lease acquisition takes the same project-VM lock shared, so no lease can
appear between the check and the restart). It then writes the fresh pre-mutation pending mount record before `Modify`
or any owed follow-up; a record-write failure follows the fallback rule without mutating the VM. `Modify` uses
`ModificationPolicyRestart` when the delta is non-empty: on an active VM (`msb.IsSandboxActive`) it stops and starts the
same VM, and on a stopped VM it persists the mounts for the next start. An empty delta with a stale fingerprint and no
pending mount record skips `Modify`: on an already-connected VM it commits the repaired fingerprint immediately, while
a stopped VM boots and commits after boot setup. The launcher re-resolves the same
VM identity and requires a fresh `ConfigMountsStrict()` readback to leave no desired delta; no fingerprint is written
before the owed boot setup. The mount live action chooses boot-scoped setup when the VM was active and the launch
changed mounts or a pending mount record exists, while a changed mount modify on a stopped VM keeps its
persisted-for-next-start behavior and runs boot setup because this run starts it. The same VM keeps its root disk and home volume. When a changed active VM's `ConnectOrStart` reports
`VMBootConnected`, the ensure path reports `VMBootStarted` so `SetUpSandbox` runs startup hooks, starts/probes dockerd,
and ensures the agent daemon with the new mounts visible. The record survives a failed reconnect or setup and makes the
next connected launch run boot-scoped setup; `SetUpSandbox` completes it only after that setup succeeds and provisioning
succeeded, and only while its ownership token still matches.

**Locking, fallback, and prompts.** The live apply runs in the ensure-vm stage under the exclusive per-`(slug, agent)`
`ensure-vm.lock`; it re-resolves and verifies the same VM identity (ID when available, else name) under that lock and
releases the lock before a fallback recreate reacquires it. Before any mutation it re-reads the persisted state and
compares it with the planning snapshot; a mismatch or an unreadable state aborts the run with an error, without writing
a pending record, modifying the VM, or using the fallback recreate. Any readback error, non-bind extra mount, SDK error, plan
conflict, identity mismatch, post-modify verification mismatch, or failed pre-mutation record write follows the
fallback rule. With `FallbackRecreate` true (no other clients attached, or the alone-authorized mount path), failure
returns to the exclusive recreate block, which re-checks `state.CountActiveClientsChecked` immediately before
destroying the VM: zero confirmed clients warns `recreating the project VM` and recreates, while any client attached or
an incomplete count (fail closed) warns and defers without a recreate warning. Because client lease acquisition takes the
project-VM lock shared, no client can acquire a lease and attach between that count and the destroy. A successful
recreate writes all desired fingerprints and clears any pending record under the exclusive project lock through
`OnVMCreated`. With `FallbackRecreate` false
(an attached env change, whether daemonless or after the user chose Restart server), failure warns, clears the pending
restart action and this launch's owned obligation through `OnLiveModifyDeferred`, writes no fingerprint, and defers the
change so the next launch retries; the pre-mutation pending record written before a failed `Modify` stays in state for
that retry. The only state write before verification/modify completion is the pre-mutation pending record; a commit
transaction failure after a successful follow-up warns and continues, leaving the record and old fingerprint for the
next launch.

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

The restart applies only to a VM that was already active when the decision was read: `SetUpSandbox` takes the in-place
restart path for `restart && !owesBootHooks` alone, where a run owes the boot hooks when its VM's guest boot-setup
marker is missing or it carries a pending mount record. A VM this run booted or carrying a pending mount record or a
missing boot-setup marker runs the boot-scoped path (startup hooks, `dockerd`, and the daemon setup), and a connected
VM carrying a pending mount record or a missing boot-setup marker with `restart` set forces the requested daemon
restart while still running the boot phases; a failed boot-scoped provisioning aborts setup before the pipeline, so
the daemon stays untouched and the pending record and missing marker stay set. A newly booted VM keeps the non-forced
fresh daemon start. The window this closes is a plan read against a running VM whose VM then stops or crashes before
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
`prepare.beginPendingLiveModify`/`completePendingLiveModify` update only the selected verified fingerprint and a fresh
boot's `persistFingerprints` installs all desired fingerprints, each through `state.WithHomeState`; pending-record
completion also clears the record only while its kind and ownership token match, and an opposite-kind pending record
is rejected without rewriting state. Dropping the preserved fingerprints
makes the next run rebuild the VM and blame a setting (e.g. the network policy) that did not change.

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
genuine config change against an existing home) still refresh fingerprints via `persistConfigHashes` from the
`OnVMCreated` callback inside the exclusive project lock; the state is never fingerprint-less on that path, so the
change detected there is real.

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
