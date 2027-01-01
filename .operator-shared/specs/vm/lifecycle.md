---
description: 'Canonical model of the `run`/`shell` lifecycle: the ordered stage ids the code constants (`internal/sandbox/lifecycle`) and the trace tests share, what each stage reads, writes and guarantees, the single authority for every cross-stage value, the liveness principle and its per-artifact rules, the mode model, and the invariants a stage change must not break.'
read_if: 'Making any change to a run/shell/session lifecycle stage or a cross-stage value — `cmd.runFunc`/`buildShellCmd`, `pruning.AutoPrune`/`PruneImages`/`keepImage`/`PruneVolumes`, `prepare.PrepareSandbox` and its steps, `session.Run`/`session.Shell`, the `--dry-run`/`--dry-run-vm`/`--serve-only` modes — or diagnosing two subsystems that disagree about what is live or current (a run that reclaims, rebuilds or reverts something it is about to use).'
---

# Run lifecycle

Tracking epic: [inoio/agents-sandbox#448](https://github.com/inoio/agents-sandbox/issues/448).

This document is the map of the `run`/`shell` lifecycle. It names the stages, the order they run in, and which stage
owns each value another stage consumes. It does not repeat the per-subsystem contracts; it links them. Read it before
moving work between stages, adding a stage, or changing who writes a value another stage reads.

The lifecycle defects this model exists to prevent were **decision-placement** bugs, not ordering bugs: one subsystem
decided "what is live/current" on its own and disagreed with another (the startup prune reclaiming the runner image a
`build` had just loaded; the `agent_version` baseline split between state and the image label). The rule that follows
from them: every cross-stage value has exactly one writer of record, and every other stage reads it or derives from it.

## Stage vocabulary

The stage ids below are the shared vocabulary. The constants-and-recorder package `internal/sandbox/lifecycle` spells
them as `lifecycle.StageID` constants, and `lifecycle.Order()` lists them in this order; `TestOrderMatchesSpec` reads
this table and fails when the two disagree, so a stage renamed or moved here is renamed or moved there, and the
reverse.

| # | Stage id           | Owner                                                  | Reads → writes                                                    |
|---|--------------------|--------------------------------------------------------|-------------------------------------------------------------------|
| 1 | `preflight`        | root `PersistentPreRunE`, `cmd.runStartupStages`       | host prerequisites → private msb runtime installed                |
| 2 | `upgrade-check`    | `cmd.runStartupStages` → `checkForUpgrade`             | launcher release, root state → self-upgrade, `updates.launcher`   |
| 3 | `prune`            | `cmd.registerStartupMaintenance` → `maintenance.Group` → `pruning.AutoPrune` | msb VMs/volumes/images, home states → reclaimed artifacts         |
| 4 | `resolve-identity` | `prepare.resolveIdentityStage`                         | cwd, agent, legacy artifacts → project key, adopted legacy state  |
| 5 | `resolve-version`  | `prepare.resolveVersionStage` → `resolveBuildVersion`  | pin, image label, `agent_version`, dead building pending marker → build version, optional upgrade candidate (non-prompting, no offered write) |
| 6 | `plan-image`       | `prepare.planImageStage` → `image.PlanImage`/`BuildImage` | build plan, Docker, optional absent-image upgrade version choice → `ImagePlan`, current image info, reasons, explicit don't-offer mark (absent target materialized) |
| 7 | `ensure-home`      | `prepare.ensureHomeForRun` → `prepare.loadHomeInputs`, `volume.PlanHomeVolume` / `volume.Manager.CommitHomeVolumePlan` | env/secrets, migration offer, state, live VM mounts → existing/recovered home volume, `HomeState`, agent version; provisional fresh-home state deferred to `ensure-image` |
| 8 | `resolve-image-disposition` | `prepare.assessReconfig`, `resolveImageDisposition` | reconfig facts, live VM, raise offers, stale reasons + upgrade cause, policy/flags → one `imageDisposition`, target plan, explicit don't-offer mark; background task registered |
| 9 | `ensure-image`     | `prepare.materializeImageDecision`/`image.BuildImage` and `prepare.commitPendingFreshHome`/`volume.Manager.CommitHomeVolumePlan` | disposition, plan, provisional fresh-home state → materialized target when `now`, final image info, deferred fresh home volume/`HomeState`, agent version, explicit don't-offer mark |
| 10 | `plan-reconfig`   | `prepare.planReconfigFromAssessment`                   | assessed fingerprints, live VM config → recreate/restart, planned home action |
| 11 | `ensure-vm`       | `prepare.ensureVMStage` → `vm.EnsureProjectVM`         | decision, image, home volume, optional `max-lifetime` → client-checked recreate, applied home action, image loaded in msb, VM up |
| 12 | `setup-sandbox`   | `prepare.setupSandboxStage` → `vm.SetUpSandbox`        | config files, boot kind → provisioned config, daemons, target     |
| 13 | `attach`          | `session.runAttach` / `session.runServeOnlySession`    | VM, target → interactive session or serve-only keeper that holds the VM with `Touch` |

Stages 1–3 run in `cmd` before `session.Run`/`session.Shell`: `preflight` and `upgrade-check` complete there, while
`prune` is only registered there and starts once the session's `ensure-vm` has created or found its VM. Stages
4–12 are the ordered `lifecycle.Stage` list in `prepare.PrepareSandbox`, run by one loop (`lifecycle.Run`); each
element calls one named `…Stage` step with the values it reads and hands its typed result (`sessionIdentity`,
`versionDecision`, `imageDecision`, `preparedHome`, `reconfigAssessment`, `reconfigPlan`) to the stages after it. There is no shared `State` bag: a step sees
only what its signature names. Stage 13 runs in `session`.

**Packages.** The layering is `cmd` → `session` → `prepare` → `vm` (`specs/architecture/package-boundaries.md`). `prepare` owns
stages 4–12, the `--dry-run` preview and the decisions only they make: the agent version and upgrade candidate
(`resolveBuildVersion`), the single image rebuild decision and background registration (`resolveImageDisposition`),
the reconfig decision and home action (`resolveReconfigDecision`, `applyReconfigHomeAction`) and the fingerprints.
`vm` holds the capabilities that act on a project VM; `prepare` reaches them only through `vm`'s exported API
(`FindProjectVM`, `ProjectVMName`, `ProjectVMHomeVolume`, `EnsureProjectVM`, `SetUpSandbox`).

Two inputs are loaded once per startup and shared by every consumer instead of being re-read: the host env/secret
files (`loadEnvFingerprints`, at the start of `ensure-home`; consumed by its state seed, `resolve-image-disposition`,
`plan-reconfig`, and `ensure-vm`) and the merged agent config files (`reprovision.LoadConfigFiles`, in
`resolve-image-disposition`'s `assessReconfig`; consumed by `plan-reconfig` and `setup-sandbox`). The
memory/disk raise offers run once in that same assessment, so the final decision uses the final desired
configuration.

**Trace.** `cmd` creates a `lifecycle.Trace` per `run`/`shell` (`newLifecycleTrace`, a test seam) and passes it down as
`RunOptions.Trace`; every stage records its id when it is reached, before its work runs. A stage a mode turns into a
no-op still records (a preview's `preflight`, a `--dry-run-vm` prepare's `ensure-vm`), a failing stage is the last one
recorded, and a stage the invocation never reaches is absent (`attach` needs a VM). A preview records nothing after
`prune`: its read-only variants of `resolve-identity` through `ensure-home` (`prepare.PreviewSandbox`) are not stages of the
trace. The trace starts in `cmd.runStartupStages`: the root `PersistentPreRunE`'s runtime preparation, the first half of
`preflight`, runs before the trace exists, so a failure there leaves the trace empty. A nil trace records nothing. The
trace is test instrumentation: nothing reads it at run time. `prune` is recorded when the command registers its
maintenance task (before `resolve-identity`), while its work starts after `ensure-vm` and runs concurrently with
`attach`; the trace records the stage, not its completion. `cmd`'s `TestRunShellRecordTheLifecycleTrace` asserts the
trace of `run` and `shell` in every mode against `lifecycle.Order()` (the mutating path through `attach`,
`--dry-run-vm` without it, a preview up to `prune`); `prepare`'s `TestPrepareSandboxSkipVMRecordsStagesInOrder` asserts
the prepare-owned part.

## Stages

**`preflight`.** The root `PersistentPreRunE` installs or inspects the private msb runtime (`msbruntime.PrepareRuntime`;
a preview only applies the private `MSB_HOME`), then `doctor.CheckAll` verifies host prerequisites and fails the run on
a missing one. Guarantees every later stage a usable runtime and Docker. `run` and `shell` skip `doctor.CheckAll`
under `--dry-run`.

**`upgrade-check`.** Offers, performs or announces a launcher self-upgrade (`../release/self-upgrade-channels.md`); an
upgrade-and-exit ends the invocation here. Skipped under `--dry-run` for both `run` and `shell`.

**`prune`.** Reclaims stale VMs, runner images, dangling Docker images, runtime RAM, and stale internal state once per
process under the liveness rules below, passing the current invocation's keys as `RetainKeys`. It is the **safe tier**:
it never removes a home volume or the state that points at a surviving one, and it only lists retired projects rather
than deleting them. The volume phase lives in `PruneVolumes`, reachable only from `volume prune`, so auto-prune and
batch `prune` can never destroy a home volume; the explicit purge removes a planned volume by name (`RemoveVolume`). It
is registered before `resolve-identity`, so it pre-resolves
those keys itself (`currentRunImageKeys`: the checkout slug plus the legacy repo slugs, best effort, nothing retained on
failure); `resolve-identity` stays the authority for the key the rest of the run uses. The task starts after the
session's `ensure-vm`, runs concurrently with `attach`, and has its output captured and replayed once the session
releases the terminal. Under `--dry-run` it only reports. A stale project VM is destroyed only under its
`ensure-vm.lock`, taken exclusively without waiting (`state.TryProjectVMLock`): a VM being created or started is
skipped and left for the next sweep, and under the lock the VM's status is read again and judged against the age, while
the destroy goes through the snapshot's identity-bound handle. A VM still present afterwards (in use, replaced under its name,
or a lock, lookup or removal that failed) has its key retained for the image phase (`PruneState.keeping`): all of that key's runner images
survive, whichever one the surviving VM uses, and the native image-data prune is deferred with it. A
dry run destroys nothing and counts from the snapshot without the lock. The other destroy paths take the same lock, so no
path judges a VM's fate from a status read outside it: the purge's sandbox phase and `sandbox remove` destroy under it
(exclusively without waiting unless `--force`, which waits) after re-reading the status under it, and `stop`/`kill`
hold it without waiting and fail on contention; the modes are stated in
`specs/volumes/runtime-management-commands.md` and `specs/state/state-model.md`.

**Background maintenance.** Stage 3 and any later startup sweep run under `maintenance.Group`: `cmd` registers each
named task before the session, the session starts the group once `prepareSandbox` returns (`RunOptions.StartMaintenance`),
and `cmd` drains it after `session.Run`/`session.Shell`. `prepare` registers a deferred runner-image rebuild through
`RunOptions.RegisterMaintenance` (the group's `RegisterOutliving`), before the group starts, as an outliving task named
`image rebuild`. A task receives only `termio.Reporter` and writes into a per-task recorder, so no task can reach the
terminal while the attach owns it. `Drain` waits up to 5 s for natural completion of bounded tasks, then cancels them
and waits another 2 s; a task that outlives that bound is reported as `did not finish` — the drain stops waiting but
cannot terminate it, so a task must honor cancellation to actually stop — and its drain-induced cancellation is not
reported as a failure. Outliving task draining runs concurrently with bounded draining: an outliving task that is
still running prints one notice naming it and that Ctrl-C cancels it, then waits for completion, and SIGINT/SIGTERM
cancels it immediately (even while bounded tasks are still draining) and reports a non-fatal `cancelled` warning naming
the kept outcome: `kept current image` when the build did not complete, or `kept completed build for next start` when
cancellation followed Docker build success. If the task has not finished when the cancellation grace expires, Drain
reports `cancellation requested; task has not finished` instead of claiming an outcome. Post-session work stays in the launcher process; there is no detached child process or job file. If it already finished during the attach, no notice or wait happens. Replay is in registration
order after the session, through the real UI, so `--quiet` and the log level still apply; a task error or panic is a
warned `maintenance:` line and never changes the session's exit status. Background image work never touches the
running VM and never writes `HomeState`; pending-image markers are prune/adoption state only and clearing one never
changes `offered_versions`. The group's context is detached from the caller's, so
a serve-only teardown does not abort a pending sweep. The one-time legacy runtime notice (`runtimemigration.ShowNotice`)
is shown at the same post-drain point: after a prepared, non-preview session, and only when the migration decision is
made or there is nothing left to decide.

**`resolve-identity`.** Looks up the agent and resolves the workspace identity (`git.ResolveIdentity`: bind root, repo
slug, checkout slug) before any artifact is touched, so every later stage keys on the checkout slug. Pre-split
legacy state is not migrated. See `specs/identity/checkout-identity.md`, `specs/worktrees/worktree-layout.md`.

**`resolve-version`.** Non-interactive resolver of the agent release to bake: an explicit pin, else the release the
existing image's label reports, else the `agent_version` cache. It reconciles the baseline from the image label, runs
the upgrade check, and returns the build version plus an optional `agentUpgrade{current, target}` candidate without
prompting or writing `offered_versions`; the candidate is withheld when the target is already offered, state is
unreadable (warned), the agent is user-provided, an explicit pin or `--no-rebuild` applies, or no newer release exists.
A user-provided agent is the one exception: the tool does not own it, so `resolveBuildVersion` returns its recorded
version before the pin, skipping label recovery and the upgrade check (empty when nothing is recorded, leaving
resolution to the build). A dead `building` pending marker is cleared here (not under `--dry-run-vm`) only after the
key's background-job lock proves the job inactive; a live job's marker is preserved, and clearing never touches
offered versions. Built or loaded markers are left for adoption. The `--dry-run` preview (`PreviewSandbox` over
`resolveStaticAgentVersion`) follows the same static precedence. Folds legacy updater state. Its `HomeState` writes
copy the authority into the `agent_version` cache (a stale or empty cache is rewritten from the label) and never write
`offered_versions` or create state. Prevents a stale `agent_version` cache from selecting a release older than the
image already holds; an explicit pin may intentionally select an older release. See `specs/state/upgrade-state.md`.

**`plan-image`.** Computes the runner-image plan (`image.PlanImage`) without building or contacting the network
(except a deferred version resolution) and returns the desired tag, source signature, build decision and reasons, plus
the current `ImageInfo` when the local Docker tag exists. If no current image exists, it resolves the mandatory version
choice first — with an upgrade candidate, an interactive non-`--dry-run-vm` run chooses building the upgrade target
now or building the current version now and recording an explicit don't-offer mark; a non-interactive run (including
`--dry-run-vm`) logs availability and builds the current version — then materializes the target immediately and returns
it as the run image; the mandatory first build
stays off the deferral path. An explicit `--no-rebuild` selecting a current pre-helper image is rejected here before
home prefill or VM work with rebuild guidance. It clears a pending-image marker whose source signature was superseded by the desired
source only while the key's background-job lock proves no live job holds it and no completed marker still matches the
currently published image, and does nothing on `--dry-run-vm`. See
`specs/runner-image/image-build.md`, `specs/runner-image/image-composition.md`.

**`ensure-home`.** Loads the host env/secrets and offers the opt-in legacy runtime-home copy before resolving the home
volume or materializing an image for it (an absent target may already have been materialized by `plan-image`). It then
resolves the project's home volume when one exists: recorded state, else the live VM's mounted
volume, else an existing volume recoverable from it (`volume.PlanHomeVolume`/`volume.Manager.CommitHomeVolumePlan`).
When the home would be
created fresh, `ensure-home` defers it: it returns an empty volume name, a pending-create flag, and a provisional
fingerprint-seeded `HomeState` carrying the current image digest. Assessment and `resolve-image-disposition` still
see the current image. `ensure-image` commits and prefills the fresh volume from
the final run image (the built target when the disposition is `now`, or the kept current image for
`background`/`keep`), so `plan-reconfig` sees the committed volume; a live VM mounting a different home volume is
recreated with the new one. Prefilling loads the runner image into msb for a throwaway task sandbox. For an existing or
recovered home it copies the run image's baked agent version from `ImageInfo` into the `agent_version` cache as the
writer of record (`persistAgentVersion`), independent of whether the profile can report its version in the VM; a
deferred fresh home gets that write from `commitPendingFreshHome` in `ensure-image`. An explicit don't-offer mark is
persisted in `ensure-image` (`persistOfferedVersion`) after the image and home are settled, for both existing and
deferred fresh homes, and never under `--dry-run-vm`. By the time `ensure-image` commits a deferred fresh home,
`HomeState` names the volume the VM will mount. Under `--dry-run-vm` a project without a home creates no volume and
writes no state: it carries the would-be name and an in-memory, fingerprint-seeded state, so the first run with a VM
creates and prefills the volume (#429). A concurrent first run that loses the state commit adopts the winner's volume
and removes its own (#431). See `specs/volumes/home-volume-recovery.md`, `specs/state/state-model.md`,
`specs/volumes/runtime-home-decoupling.md`, `specs/volumes/legacy-runtime-migration.md`.

**`resolve-image-disposition`.** Loads the merged agent config once, reads the live VM once (`readLiveProjectVM`:
lookup, persisted config, agent config files), and offers the recorded memory/disk raises once through
`assessReconfig`, producing the shared reconfig assessment and effective run options. It then owns the single rebuild
decision for the run: a pending marker targeting the upgrade version suppresses the duplicate upgrade cause when it is
`built` or `loaded` and still matches the currently published image, or `building` with a live background job (a dead
`building` marker does not); before that suppression an unpinned plan whose observed current image label differs from
its planned target replans from the observed current version, while an explicit pin stays authoritative;
`--dry-run-vm` logs any
available upgrade and treats it as non-interactive (no prompt, task, marker, or offered write).
It combines the stale `ImagePlan.Reasons` and the optional upgrade cause into one cause list, one eligibility check,
one dialog, and one target plan. Background is eligible when a current image exists, a maintenance registrar and
background image store are available, the per-key background-job lock is free at disposition (probed; a live job for
another target omits the background option), no `--rebuild` or changed explicit tool-managed `--agent-version` pin
applies, and not `--dry-run-vm`; VM liveness and reconfig recreate/restart no longer gate it. Stale-only causes follow
`image.rebuild` (`now`, `background`, `ask`; unset defaults to `now`, and an empty environment variable is treated as
unset while an empty config-file value is rejected by validation; explicit `background` still defers non-interactively
while eligible; `ask` prompts once on an eligible interactive run and falls back to `now` non-interactively or when
ineligible). An upgrade cause always prompts interactively regardless of `image.rebuild`; non-interactively it logs
availability and keeps the current version while any stale cause still follows `image.rebuild` for that current
version. The single dialog offers `Rebuild now`, `Rebuild in background` when eligible, `Skip this rebuild`, and with
an upgrade cause `Skip and don't offer <target> again`; rebuild-now/background target the upgrade version when an
upgrade cause exists, and skip keeps the current image/version for this run only. `--rebuild` forces a rebuild now with
no background or skip; with an upgrade cause it offers rebuilding the upgrade or rebuilding the current version
without offering the target again (recording the explicit don't-offer mark). Under configured `ask`, a `now` or
`background` answer may offer to remember `image.rebuild` in the user layer once the final disposition is settled (so
a fallback to `now` does not remember `background`); skip and don't-offer never offer remember. A configured `now` or
`background` answer prints one info line naming `image.rebuild` and the final settled disposition, suppressed when an
interactive upgrade prompt drove the decision. `background` registers the outliving `image rebuild` task via
`RunOptions.RegisterMaintenance` after the final eligibility check, falling back to `now` when no registrar/store is
available, eligibility was lost, or task registration rejects it; its pre-build failure/cancellation clears the marker and its post-build
failure/cancellation keeps the `built` marker, writing no offered mark either way.
`--no-rebuild` keeps its reuse path for a helper-compatible current image. Only an explicit don't-offer choice returns an offered mark, persisted later in
`ensure-image`. See `specs/runner-image/image-build.md`.

**Host-copy question.** `ensure-image` ends by settling an earlier host copy on the home volume
(`specs/configuration/drop-in-provisioning.md`), which may replace the home volume and remove the stopped project VM
before `plan-reconfig`, which then plans for a project without a VM.

**`ensure-image`.** Materializes the planned target (`image.BuildImage`, which rechecks the decision under the
per-key build lock and fails closed on an inspection error) only when the disposition is `now` and the plan still
needs a build; the absent-image target was already materialized by `plan-image`, and `background`/`keep` keep the
current image. It then commits a fresh home volume deferred by `ensure-home`, creating and prefilling it from the
final run image before `plan-reconfig`/`ensure-vm` so the new volume's `/home/dev` files always match the image the
VM mounts. Returns the final `ImageInfo` carrying the Docker tag, the content-addressed msb ref, the digest and the
baked agent version. `ensure-home` records the initial current-image agent version for an existing or recovered home;
for a deferred fresh home, `ensure-image`'s `commitPendingFreshHome` records it after committing the volume. After a
`now` build changes the image version, `materializeImageDecision` records the final image's agent version again (for
an existing or recovered home). The stage also persists the explicit don't-offer mark for an upgrade (`OfferedVersion`)
after materializing and committing any deferred fresh home, never under `--dry-run-vm`; no mark is persisted when the
user merely accepted a rebuild or skipped it. A non-deferred home state still aligns its digest to the final run image when
there is no running VM to recreate, whether the state was fresh, recovered, or pre-existing. The build stamps the resolved release as the image's `agent-version` label,
the version authority. The stage itself does not load the image into msb: the stage that first needs it there loads it
under that ref (`image.EnsureLoaded`), skipping the load when the cached content already matches — except that
committing a deferred fresh home volume (`commitPendingFreshHome`) creates and prefills it from the final image, whose
prefill imports the image and calls `image.EnsureLoaded` before its throwaway task sandbox. Guarantees a Docker image
whose content every later stage refers to by the same ref. See `specs/runner-image/image-build.md`,
`specs/runner-image/image-composition.md`.

**`plan-reconfig`.** Uses the assessment's already-read live VM (`liveProjectVM`), config files, and effective options
to decide recreate vs daemon restart vs live modify vs nothing against the final run image (`resolveReconfigDecision`),
including a durable `HomeState.PendingLiveModify` record whose kind plans as changed independently of fingerprint
equality. For a real run it resolves the home-volume action (keep/migrate/reset) without applying it; `ensure-vm`
applies it under the exclusive project lock only after the recreate's attached-client check confirms the recreate
proceeds. A background choice never changes the recreate/restart decision: `plan-reconfig`/`ensure-vm` apply the same
recreate/restart and home action on the current image this run (including a stopped or absent VM started/recreated on
the current image with this run's desired configuration), while only the image build/adoption is deferred; a `now`
switch to a changed image follows the existing recreate and home-volume policy. Guarantees `ensure-vm` a decision, the
VM handle the decision was read from (`reconfigPlan.existingVM`), and a deferred recreate that leaves the persisted home
state untouched for the next launch. Under `--dry-run-vm` a migrate or reset action is left uncommitted. See
`specs/vm/reconfig-decision.md`.

**`ensure-vm`.** Creates, starts, recreates or reconnects the project VM, starting from the handle `plan-reconfig` read
instead of looking the VM up again on the ordinary path. A live env/mount apply runs first under the exclusive
per-project `ensure-vm.lock`; it re-resolves the named VM and verifies the same identity (ID when available, else name)
before `Modify`, and a fallback releases that lock before the exclusive recreate reacquires it. Creation and recreation
take the same lock exclusively; a recreate counts active clients under that lock, applies its home action only when the
count confirms no client attached, and defers otherwise without mutating state. Starting or reconnecting to an existing
VM without a live modify takes the lock shared for the connect-or-start (`resolveExistingVMUnderStartLock`), so
concurrent starters never wait on each other but a prune cannot destroy a VM mid-start. The post-lock re-check already
holds the lock exclusively and must not take it shared again: a second flock on another file description would wait on
itself. The shared acquire waits, without honoring cancellation, while another process creates or recreates the same
key's VM, including that creation's image load; this is the accepted cost of excluding a prune. A VM gone or replaced by the time
connect-or-start runs (a prune that won the lock) fails the run with a rerun hint rather than being created there: the
plan was made for the kept VM, and applying it to a fresh one would skip what a creation needs; the next run plans
afresh. Creation includes the create-only inputs threaded
from `RunOptions`: the optional `max-lifetime` bound on the VM's uptime since its last start (`RunOptions.MaxLifetime` →
`msb.SandboxSpec.MaxDuration`) and nested virtualization (`RunOptions.NestedVirt` → `msb.SandboxSpec.NestedVirt`); a
creation first loads the runner image into msb
unless it is cached with matching content (`createProjectVM` → `image.EnsureLoaded`), then invokes
`ProjectVMCreation.OnVMCreated` immediately after `createProjectVM` succeeds, while the exclusive project lock is still
held and before `EnsureProjectVM` returns (never for connect/start). `prepare.ensureVMStage` installs an `OnVMCreated`
callback that persists all desired fingerprints and clears any pending live-modify record (`persistConfigHashes` →
`persistFingerprints`) and the plan's owned pending state, because the fresh VM boots and runs fresh setup instead of
resuming a live mutation; the held project lock excludes live-modify writers, so it cannot erase a newer pending record.
When a VM is actually created or recreated on the image a pending-image marker targets, the marker is cleared here;
reading the new tag alone never clears it. Returns the boot kind. A connected VM is held with a `Touch` keeper through
reconciliation (`specs/vm/startup-keepalive.md`). Skipped under `--dry-run-vm` (no VM, nil sandbox). See
`specs/vm/reconfig-decision.md`, `specs/identity/sandbox-identity.md`, `specs/vm/idle-timeout.md`.
A VM that `ensure-vm` creates is created fresh: a warm start spawned from a captured baseline is not
adopted (`adr/0003-warm-start-snapshots.md`).

**`setup-sandbox`.** Provisions the agent config files and records boot provenance on a fresh boot
(`recordImageProvenance`). Every run provisions the agent config (the main config's launcher keys, drop-in copy, mirror,
state defaults); `home:` files are written once per VM start and again when a later run retries an unfinished boot
setup (a boot-scoped run forgets the record first, so the hook scripts are written again). `reprovision.Provision`
records their digests in
`/tmp/agents-sandbox-home-files.json` after a provisioning that succeeded, and `/tmp` is emptied by every start, a mount
restart included. While the record exists, a run writes no home file, names those whose host content, mode or `keep-login` flag differs
from it or that the host removed and this run's provisioning did not already remove or replace in the VM, and leaves them out of
the provisioning outcome's `LauncherHomeFiles`. The record, rather than the boot kind, decides so that
a failed or interrupted first provisioning is retried by the next run. Next to it on the same `/tmp` tmpfs,
`reprovision.MarkBootSetupDone` writes the boot-setup marker `/tmp/agents-sandbox-boot-setup-done` after the ready
hooks of a boot-scoped run that provisioned and still owns its pending record at the write — the ready phase
rechecks ownership immediately before the marker write, so a run that lost its record there (replaced while the
hooks ran, or its own record dropped at entry or after provisioning) completes nothing and leaves the marker
missing for the launch that replaced the record; every VM start empties `/tmp`, so a missing marker means the boot
setup is owed. A marker read error (`reprovision.BootSetupDone`) fails setup closed and never counts as missing. A
marker-present connect with no other boot-scoped obligation takes the ordinary path and no boot-setup lock.

A run that executes the boot hooks is boot-scoped: the marker is missing, or it carries a pending mount record it
still owns (kept even with the marker present, because a completion failure leaves the record set and the next run must
discharge it). A boot-scoped run removes the written-home-files record before provisioning and fails when it cannot, so
every home file is written: the hook scripts are among them and `/tmp` is writable by the agent. The record's
handover — the boot's removal, the provisioning's read that decides the home files, and the provisioning's record
write — runs under the exclusive per-project `ensure-vm.lock` (`SetUpSandbox`'s `provisionWrittenHomeFiles`), which
releases before provenance recording, hooks, and daemon work, so a client attaching while another one boots the VM
cannot write the record in between the removal and the read and make the boot skip its home files and run its hooks
against the attaching client's host snapshot (#1500). A run that did not boot the VM re-checks its pending record's
ownership under that lock before the removal and the write: a superseded run writes nothing and writes no marker, so
its older home files cannot overwrite a replacing run's setup and the marker stays missing for the next run. A
connected run that lost its pending record at the entry check carries that loss into the locked check and likewise
writes no home file, runs no hook, and writes no marker. The
boot-scoped run takes the per-key `boot-setup.lock` (`AcquireBootSetupLock`, beside `ensure-vm.lock`) before that
handover and holds it through its ready hooks. After acquiring it, a run that read a missing marker re-checks the
marker: when another run finished the boot setup while it waited (marker present and no pending mount record), it
releases the lock and runs the ordinary connect path without provisioning boot-scoped, running hooks, or writing the
marker. A second run that still owes waits interruptibly on the lock, printing one note; two runs that both read the
missing marker run the boot setup once. A run that booted the VM (created or started) keeps its boot pipeline when a
replacement launch takes over its pending record. A connected launch whose provisioning was skipped because it was
superseded runs connected-only setup, skips the hook phases, and writes no marker, so a missing marker stays missing
and the next run reruns the boot setup. The lock order is boot-setup → `ensure-vm.lock` for the handover; no holder of `ensure-vm.lock`
(creation/start, client lease, destroy) takes the boot-setup lock, so they cannot deadlock. Every return from
`SetUpSandbox`, including an interrupted hook (`ExitError{Code: 130}`), releases it, and a hard process exit drops the
flock. No home target is in `ConfigFiles.Remove`, since nothing would write a removed one again.

A boot-scoped provisioning failure still records boot provenance on a booted VM, then aborts setup before hooks,
dockerd, and the daemon, naming the failed provisioning and that the boot hooks did not run; a missing guest helper
stays fatal with recreation guidance. The failure leaves the VM running, preserves the pending obligation, and writes no new marker; the marker
stays missing if it was already missing, while a non-boot-scoped run keeps the non-disruptive warning. On a boot-scoped
VM it runs the boot pipeline: startup hooks,
starts dockerd (reporting whether the image has `dockerd`; a startup failure aborts), docker hooks (warning when Docker
is off), the agent daemon, and ready hooks, then writes the marker and resolves the attach target, including
`--worktree` (`ResolveTarget`). Only a run that provisioned and still owns its pending record at the ready-phase
recheck writes the marker; a marker write failure warns and
continues, leaving the marker missing if it was already missing and otherwise keeping the existing marker. Hooks run only on a boot-scoped VM, never on an ordinary
connect or the config-restart path; a restart on an already-running VM restarts only the daemon. A nested-virt
sandbox gets guest `/dev/kvm` permissions from the microsandbox runtime at creation (`NestedVirt`); `SetUpSandbox` has
no guest KVM device step. A worktree resolve gives a transient daemon answer up to 15 s of its own before reporting
it. The dockerd and agent daemon readiness waits (`resolvedReadyTimeout`) take
`RunOptions.DockerReadyTimeout`/`DaemonReadyTimeout` (the `docker-ready-timeout`/`daemon-ready-timeout` config keys)
when positive, else the package default (`dockerdReadyTimeout` 30s / `daemonReadyTimeout` 60s). A startup keeper holds
the VM through setup until the session handoff (`specs/vm/startup-keepalive.md`). A connected launch carrying a
pending mount record or a missing boot-setup marker takes the boot-scoped path (hooks, dockerd, fresh daemon setup)
instead of the restart early return; when `restart` is also requested on that connected VM the daemon start is forced
(`forceRestart := restart && !boot.Booted()`), while a failed boot-scoped provisioning aborts setup before the pipeline
so the running daemon is never discarded for config that was never written and the pending record and marker stay
set. `vm.SetUpSandbox` takes the launch's owned pending live-modify record (kind + token + ownership check + completion
callback): an env record with a daemon restart uses the in-place restart path; a mount record, or a booted/restarted
VM, uses the boot pipeline. It checks the persisted record still matches this launch's kind and token through
`StillOwner` at setup entry, under the project lock before provisioning for a run that did not boot the VM, and again
before the Docker/ready hook phases and each in-place or forced daemon restart; a replaced/completed record, a check
error, or a missing check fails closed, clearing the restart request and skipping the pending-record follow-up, forced
restart, and completion; the ready phase repeats the check immediately before its marker write, so a record lost
after it (or dropped earlier) also leaves the marker missing. A connected launch whose provisioning was skipped — because it was superseded at entry or
under the project lock, or its locked ownership check failed — yields those boot phases and never discharges the marker
or the pending record. A launch that booted the VM (created or started) keeps its boot pipeline (startup, Docker,
and ready phases) when a replacement launch takes over its pending record. Startup-phase hooks run
after the entry check and before the mid-pipeline ownership recheck, so ownership loss during startup does not
retroactively stop the hook already running. While ownership holds, the completion
callback commits the matching kind's verified fingerprint and clears the record in one token-checked `HomeState`
transaction only after the follow-up succeeds and the parent context remained active (a canceled ready hook returns
`ctx.Err()` and retains the record); provisioning or setup failure leaves the record set
for the next launch, and a state transaction failure warns and leaves it set too. Skipped under `--dry-run-vm`. See
`specs/vm/startup-hooks.md`, `specs/vm/detached-jobs.md`, `../agents/opencode2.md`.

**`attach`.** Waits, best effort and holding the VM, until the daemon of an agent with a `DirectoryLoader`
(opencode2) has loaded the attach target, then opens the interactive session as a login shell (`runAttach`), with the notify watcher and host link
opener alongside; `shell` attaches a plain login shell. Under `--serve-only` the attach is replaced by a keeper that
holds the VM until EOF/SIGINT/SIGTERM (`runServeOnlySession`); both flows hold the client lease through
`withClientSession`, which releases it before the last-client reap. The session releases prepare's startup keeper at
the attach or serve-only handoff, and the serve-only keeper holds the VM with the shared `Touch` keepalive
(`specs/vm/startup-keepalive.md`, `specs/vm/detached-jobs.md`); a keep with no reachable serve binding
(`reconfigDecision.ServePortDeferred`) makes `serveOnlyMessage` state the agent server is unreachable and withhold the
connect URL until the next recreate; when it does hand out a URL, its stop hint names the key that can actually cancel
the run — Ctrl-D for a watched terminal stdin, else Ctrl-C. A deferred keep takes no client lease and runs no reaper and
returns cleanly, so its own remedy
(stop the attached clients and re-run to recreate) stays reachable. Under `--dry-run-vm` it prints the would-start line and returns. An attach that
fails without a signal looks the project VM up once, bounded, as a best effort: when the VM is gone, inactive
(stopped, crashed, created), or draining, the run reports that the VM stopped during the attach and to run again (the
runtime's own error moves to `-v`); a running, paused, or starting VM, or a failed lookup, keeps the attach's error. A
runtime that still reports a just-killed VM as running keeps the old message too. The memory/disk raise offers run before this and are unchanged.

## Cross-stage authorities

Each value has one writer of record. A reader never re-derives it from a second source and never writes it back.

- **Project key / identity.** Writer: `resolve-identity`. The checkout slug names state, VM, home volume, locks and the
  runner image; the repo slug names the per-slug config dir and the grouping label. A legacy adoption changes the
  effective slug before any artifact is touched. `prune`'s pre-resolved retain keys are a best-effort projection of it,
  not a second authority. (`specs/identity/checkout-identity.md`)
- **Agent version.** Authority: the runner image's `agent-version` label. `HomeState.agent_version` is a cache that
  follows it. Writer of record: the image-ensuring path — `ensure-image` surfaces `ImageInfo.AgentVersion`; `ensure-home`
  persists the initial current-image version for an existing or recovered home, and after a `now` build changes it
  `materializeImageDecision` persists the final version (for a deferred fresh home, `ensure-image`'s
  `commitPendingFreshHome` persists it); `build` writes it through `image.Build`. `resolve-version`'s reconciliation copies the label into
  the cache and is never the only writer. Boot provenance in `setup-sandbox` is a separate source, not label recovery:
  on a fresh boot `recordImageProvenance` records the agent and docker sources and, for a tool-provided agent, detects
  the running agent's version via its `VersionCmd()` and writes that detected value to the cache. Every registered
  profile, `hermes` included, has the same three sources and none has a distinct one: an `UpgradeChecker` resolves the
  release, `ImageSpec.VersionArg` bakes it into the label, and a `VersionProvider` reports it in the VM at boot.
  `internal/agent/version_sources_test.go` fails for a profile that lacks one.
  (`specs/state/upgrade-state.md`)
- **Runner image ref.** Content-addressed; the authority is the Docker image ID, which equals the msb config digest.
  Writer: `plan-image` for the mandatory absent-image build, `ensure-image` for a `now` materialization; later stages
  read the resulting `ImageInfo`. The Docker tag is a stable name, never an identity.
  (`specs/runner-image/image-build.md`)
- **Home volume.** Authority: `HomeState.home_volume`; when state is lost, the live VM's mounted volume. Writer:
  `ensure-home` for an existing or recovered home and `ensure-image`'s `commitPendingFreshHome` for a deferred fresh
  home, changed later only by the home action `ensure-vm` applies under its recreate lock. (`specs/volumes/home-volume-recovery.md`,
  `specs/state/state-model.md`)
- **Fingerprints and pending live-modify record.** Fingerprints are written when a VM is created (`ensure-vm`,
  through `OnVMCreated` while the exclusive project lock is still held), seeded into a fresh state by `ensure-home`
  (or `ensure-image`'s `commitPendingFreshHome` for a deferred fresh home), and otherwise committed per applied live
  env/mount change only after the owed follow-up succeeds (`setup-sandbox`), except for the immediate-completion paths
  that owe no setup follow-up: a connected daemonless env update commits once verification succeeds
  (`completeLiveModify`, `internal/sandbox/vm/live_modify.go`), and a connected mount no-op with no prior pending record
  commits the verified fingerprint before setup. A live env/mount action writes the durable pre-mutation
  `HomeState.PendingLiveModify` record (`kind` + ownership token) before any `Modify` or follow-up (`ensure-vm`);
  opposing kind is rejected fail-closed. At setup entry and before the Docker/ready hook phases and daemon restarts,
  `setup-sandbox` verifies the persisted record still matches this launch's kind + token, failing closed without the
  gated follow-up, forced restart, or completion on a replaced record or check error; startup-phase hooks run between
  the entry check and the mid-pipeline recheck. For a change that owes a setup follow-up, the verified fingerprint +
  record clear commit in one token-checked transaction from the completion callback after provisioning, the daemon
  restart/boot-scoped setup, and an active parent context (a canceled ready hook retains the record). Every other state
  rewrite carries fingerprints forward unchanged; a fresh creation/recreation writes all desired fingerprints and clears
  any pending record under the lock. Read by `plan-reconfig`, which treats the record's kind as changed independently of
  the persisted fingerprint. (`specs/vm/reconfig-decision.md`, `specs/state/state-model.md`)
- **Liveness.** Decided once per process by `prune`, under the rule below.

## Liveness

**Principle.** An artifact is live, and must not be reclaimed, if **any** of these holds: a kept VM holds it — or, for a
runner image, a kept VM of its key exposes no reference, so none can be ruled out as its own; it belongs to the current
invocation's key; or it was used within the prune age and its project is not being retired in this pass. Recent use does
not save an artifact whose key's VM is reclaimed (`ToPrune`); only a kept VM or the invocation's own key does. A key
with no VM is **not yet retired** for its runner image — a `build` loads its image before any VM exists. A home volume
follows the kept-key clause rather than the retirement one: a kept VM's key or the invocation's own key keeps it
regardless of age (`keepsVolume`). Beyond that it ignores VM retirement — a `ToPrune` or VM-less key keeps it while the
volume is younger than the age and reclaims it once older, unless a `HomeState` reference or an adoption claim records
it.

`internal/sandbox/pruning/liveness.go` is the only implementation of these rules (`prunable`, `retires`, `keepsVolume`,
`keepImage`, `allowsNativeImagePrune`, `WithoutVMRetirement`); a change to what counts as live goes there. The key-unaware
sweeps are the exceptions: `PruneStorage` is age-only, and the native image-data prune reclaims cached image data no
sandbox or snapshot holds, so it is gated on these rules instead of applying them (below). `pruning.buildPruneState` builds every input once: it classifies project VMs into `ToPrune`
(stopped and older than the age; their keys are retired in this pass, `PruneState.retires`), `ToKeep` (every other
project VM) and neither (no VM), and records the current invocation's keys as `RetainKeys`. Each artifact kind applies
the principle as follows:

| Artifact     | Reclaimed when                                                                                       | Retained by                                                                     |
|--------------|-------------------------------------------------------------------------------------------------------|----------------------------------------------------------------------------------|
| Runner image | not retained, and its key is in `ToPrune`, it parses no agent, or it was last used beyond the age (`keepImage`) | a kept VM's config holds it, or its key's kept VM exposes no reference; its key is in `RetainKeys`; retained by a live pending-image marker; used within the age, unless its key is in `ToPrune` |
| Home volume  | its key is not kept (`keepsVolume`), it is older than the age, and neither a `HomeState` references it nor an adoption claim names it — in `volume prune` only (`PruneVolumes`); the purge removes a planned volume by name (`RemoveVolume`), never the `prune` stage | a kept key (`keepsVolume`: a kept VM's key or one in `RetainKeys`) regardless of age; a referencing `HomeState`; an adoption claim naming it |
| Project VM   | stopped and older than the age — including the current invocation's own VM                             | running, or stopped within the age                                              |
| Runtime memory backings | older than the age (`PruneStorage`, the runtime's own age-based sweep) | newer than the age; not key-aware |
| Task sandbox | stopped                                                                                               | running; never counts toward its project's liveness                             |

A key's live pending-image marker (a `state.PendingImage` sidecar younger than the prune age, or any marker whose
per-key background-job lock is held by a live job) retains every runner image of its key while building, retains the
pending content reference and any `reused_ref` recorded before loading when built/loaded, and defers the native
image-data prune; the Docker-image pass is skipped while any per-key background-job lock is held or any live building
marker exists, so a held job lock defers the Docker sweep even when its key carries a completed `built`/`loaded`
marker. An expired marker with no live job is cleared by a mutating prune and no longer retains anything. `PruneState`
snapshots the held job-lock keys alongside the markers in `buildPruneState` and refreshes both in
`pruneImagesUnderLock`, propagating a lock-check error rather than treating a live job as dead; a held lock counts as
live for `hasLivePendingImage`, `hasLiveBuildingPendingImage`, `keepsPendingImage`, and native-image-prune gating. Marker mutations take the shared
pending-image coordination lock, and the image phase takes it exclusively across refreshing the marker snapshot and
the destructive sweeps, so a reservation, loaded ref, or reused ref published after an earlier snapshot cannot be
reclaimed. Expiring a marker re-reads it and re-checks expiry under the state locks while the per-key job lock is
held, so a fresh replacement marker written after the snapshot is preserved, and a marker whose per-key background job
still holds its job-liveness lock is left intact. Markers are prune/adoption state only and have no trigger or
offered-version coupling; clearing an expired marker never touches `offered_versions`. Adoption clears the marker
only for a `built` or `loaded` marker, only after a VM is created/recreated on the target digest/ref (or its source
signature when a post-build inspection failure left digest/ref empty), and only under the per-key job lock so a live
job's progress update cannot race a cleared marker; a `building` reservation never matches adoption. A marker
superseded by a newer desired source clears best-effort under the same job-lock check unless it is a completed marker
still matching the currently published image.

`keepImage` decides in this order, first match wins: a kept VM's config holds the ref (keep) → its key's kept VM exposes
no ref, so the one it boots from is unknown (keep) → its key is in `RetainKeys` (keep) → a live pending-image marker
retains it (keep) → its key is in `ToPrune`
(reclaim) → it parses an agent and was used within the age (keep) → reclaim. The current invocation's key therefore wins
over a `ToPrune` entry for the same key. A kept VM whose `SandboxHandle.Image` is empty — its config was unreadable, or
its rootfs source did not decode — keeps every image of its key from the launcher's removal, because no candidate can
be ruled out as the VM's own. Used within the age means a positive
`PruneState.Age` and a `LastUsedAt` — falling back to `CreatedAt` when the reference was never used — inside that window;
a zero age disables recency retention, and an unknown timestamp counts as not within the age.

Retirement is a property of a pass that removes VMs. A pass that removes none retires no key: `image prune` runs the
image phase on `PruneState.WithoutVMRetirement`, which counts every listed project VM as kept, so the launcher leaves
the stale VM's own ref alone until a `prune` reclaims that VM. That equivalence is scoped to the VM's own ref: batch
`prune` fills `RetainKeys` with each stale VM it cannot remove (`PruneState.keeping`, fed by `PruneSandboxes`'
left-in-place set), and `keepImage` keeps every ref of a retained key, while `WithoutVMRetirement` leaves `RetainKeys`
untouched by design, and it is empty for `image prune` because `InvokePruneFunc` passes no keys of its own — so another,
aged-out ref of the same stale key that nothing else references is still reclaimed by `image prune`. The keys `keeping`
adds to `RetainKeys` are only snapshot-stale (`ToPrune`) keys, never `ToKeep` ones: every left-in-place outcome above —
including a post-lock re-check that finds the VM running — leaves a stale key in that set. Neither defers the
native image-data prune by itself; the gate below decides.

The native msb image-data prune (`Image.Prune`) takes no age and no keep set (the Go SDK exposes neither): it drops
every ref whose manifest no sandbox rootfs or indexed snapshot holds, then the manifests and layers that become
unreachable. Invariant: **it does not remove a runner ref the launcher retained.** `nativePruneSpares` therefore lets it
run only when every retained runner ref — kept by `keepImage`, or surviving a failed removal — is held by a kept VM's
config or shares the manifest digest of one that is. An empty digest matches nothing. One gap remains, because the SDK does not expose the
manifest a VM pinned: a held ref reloaded under the same name (a legacy name ref after a cache refresh) no longer
points at it, so the sweep can take that ref and others on its new manifest. The pinned image survives. Foreign refs do not gate it, so
it can reclaim them. `ImageRemove` collects the manifests and layers its own ref orphans on a best-effort basis: an entry it cannot
claim because it is busy stays behind with the removal still succeeding, so a deferred sweep leaves the orphans of
interrupted removals and any busy backing. It also skips an entry it cannot claim, so a concurrent
pull, import, or export leaves the pass partial: `ImagePruneReport.SkippedInUse` counts those busy entries, not data
retained for a sandbox or snapshot. It additionally runs only outside `--dry-run`, when no live pending-image marker exists, and when `RetainKeys` is empty,
because a `run` may still be loading the image it retains a key for and a background build may still need its pending
image: a `run` with retained keys defers it, as does a batch `prune` that leaves a stale VM in place — the only
left-in-place outcome `keeping` adds.

Docker images are reclaimed one by one: each enumerated dangling candidate is re-inspected, kept when it vanished or gained a tag since the list, and otherwise removed by its image id. The launcher never calls a daemon-wide image prune. That prune deletes the containerd leases that protect another process's in-flight image export, so a concurrent `run` fails with `cannot export Docker image: … lease "…": not found` (moby/moby#53321). A failed removal is warned and skipped; the report names only the images actually removed.

The current invocation's own stale VM is reclaimed on purpose: project VMs are ephemeral and recreated by `ensure-vm`,
while what the run actually reuses — its runner image (retained by key) and its home volume (retained by its state
reference) — survives. `TestBuildThenRunKeepsTheBuiltImage` (`cmd`) pins it end to end: a `run` after a `build`, with the project's only VM
stale, keeps the built image and does not reimport it, and fails when the run passes no keys.

## Mode model

`runoptions.ResolveMode` maps the flags to one `options.Mode`; `Mode.Previews()` is `--dry-run`, `Mode.SkipsVM()` is
`--dry-run` or `--dry-run-vm`. Serve-only is orthogonal to the mode.

| Stage              | `run`                | `run --dry-run`               | `run --dry-run-vm`                    | `shell`           |
|--------------------|----------------------|-------------------------------|---------------------------------------|-------------------|
| `preflight`        | yes                  | runtime home only, no doctor  | yes                                   | as `run`          |
| `upgrade-check`    | yes                  | skipped                       | yes                                   | as `run`          |
| `prune`            | yes                  | report only                   | yes                                   | as `run`          |
| `resolve-identity` | yes                  | read-only adoption            | read-only adoption                    | as `run`          |
| `resolve-version`  | yes                  | read-only (no upgrade check)  | yes                                   | as `run`          |
| `plan-image`       | yes                  | read-only build decision      | yes (materializes an absent target)   | as `run`          |
| `ensure-home`      | yes                  | read-only probe               | recover/reuse only; no new home       | as `run`          |
| `resolve-image-disposition` | yes         | —                             | yes (resolves `now`, no prompt/task)  | as `run`          |
| `ensure-image`     | yes (materializes when `now`, commits deferred fresh home) | build decision only | yes (materializes `now`; no new home) | as `run`          |
| `plan-reconfig`    | yes                  | —                             | yes, home action uncommitted          | as `run`          |
| `ensure-vm`        | yes                  | —                             | skipped                               | as `run`          |
| `setup-sandbox`    | yes                  | —                             | skipped                               | as `run`          |
| `attach`           | session or keeper    | preview line                  | would-start line                      | login shell       |

- **`--dry-run`** is a read-only preview (`specs/architecture/dry-run-preview.md`): `session.previewAndRender` runs read-only variants of
  `resolve-identity` through `ensure-home` (`prepare.PreviewSandbox`), reports would-build/would-reuse, and returns before
  `prepare.PrepareSandbox` is ever entered. No build, pull, network version lookup, volume, state write or VM. Its
  report-only prune is bounded by the maintenance drain and still makes no changes.
- **`--dry-run-vm`** prepares for real through `plan-reconfig` (the KVM-less mode) and stops before `ensure-vm`. It
  builds the Docker image (always resolving the disposition `now`, never prompting or registering a background task)
  but loads nothing into msb and never creates a home volume; a fresh project's state stays in memory. It reports a
  configured `max-lifetime`.
- **`--serve-only`** runs every stage; `attach` is replaced by the lease-holding keeper.

## Invariants

A change to any stage must keep all of these. Each names the spec that owns the detail.

- Every cross-stage value has exactly one writer of record (above); a second stage that needs it reads or derives it,
  never re-decides it.
- A run never reclaims the runner image or the home volume it is about to use (Liveness;
  `specs/runner-image/image-build.md`).
- The `prune` stage is the safe tier: it never removes a home volume or the state that points at a surviving one, and it
  only lists retired projects. The approval-gated volume phase is reachable only from `volume prune` and the purge
  (`specs/volumes/runtime-management-commands.md`).
- A key with no VM is not yet retired for its runner image; only its home volume ages out, and only once no `HomeState`
  reference or adoption claim records it (Liveness).
- The image's `agent-version` label is the version authority; a cache that disagrees is rewritten, never built toward
  (`specs/state/upgrade-state.md`).
- `offered_versions` is written only for an explicit don't-offer-again choice, and no background task writes
  `HomeState` (`specs/state/upgrade-state.md`).
- The msb image ref is a pure function of `(slug, agent, docker image ID)` (`specs/runner-image/image-build.md`).
- A state rewrite preserves the fields it does not own, through the locked transaction API, and never holds a state lock
  across msb I/O (`specs/state/state-model.md`).
- Reconfig and every other state rewrite carry the fingerprints forward; only VM creation writes the full
  fingerprint set, while an applied live env/mount modification commits only its matched fingerprint together with
  clearing its `PendingLiveModify` record once the follow-up succeeds, or immediately on the no-follow-up paths
  (connected daemonless env update, connected mount no-op with no prior pending record) (`specs/vm/reconfig-decision.md`).
- Pre-split legacy state is not migrated; every artifact is keyed by the checkout slug (`specs/identity/checkout-identity.md`).
- A lost state recovers the live VM's home volume before minting a new one (`specs/volumes/home-volume-recovery.md`).
- A connected project VM stays held from `ensure-vm` through setup until attach or serve-only ownership takes over
  (`specs/vm/startup-keepalive.md`).
- `--dry-run` performs no mutation and no network request (`specs/architecture/dry-run-preview.md`).
