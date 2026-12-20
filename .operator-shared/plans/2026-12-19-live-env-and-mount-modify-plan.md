# Live Env and Mount Modification Implementation Plan

> **Superseded in part (2026-12-20):** the pending-marker fields (`PendingDaemonRestart`/`PendingBootSetup`/their tokens),
> their writers/retry branches, and the ordering clauses below are replaced by the single pre-mutation
> `HomeState.PendingLiveModify` record in
> [2026-12-20-live-modify-pending-record.md](2026-12-20-live-modify-pending-record.md). Follow that record and the owning
> `specs/` files for the pending-state contract; this plan remains for the live env/mount modify design and tests.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Apply env-only changes live and extra-host-mount-only changes through a stop/start Modify of the existing project VM instead of recreating it, with recreate fallback and correct fingerprints.

**Architecture:** Extend the `msb` seam with the 0.8.7 env/mount modify fields, a `ConfigEnv` readback, and a strict `ConfigMountsStrict` readback. `reconfig` adds live env/mount intents and action-specific prompts; `prepare` passes the intent and selected fingerprint/pending-marker writers into `vm`. `vm` applies a live modify under the exclusive project lock, verifies the persisted result, writes only the applied fingerprint plus its durable pending marker (`PendingDaemonRestart` for env, `PendingBootSetup` for a mount-triggered boot), and falls back to the existing recreate path (or defers for an attached client) on failure. Fallback re-checks attached clients inside the exclusive recreate lock immediately before destroying the VM. Mount modification uses `ModificationPolicyRestart`; env uses `ModificationPolicyNoRestart` plus the existing daemon-restart path. Pending markers are honored on later launches and cleared only after the restart or boot setup they name succeeds.

**Tech Stack:** Go 1.27, microsandbox Go SDK 0.8.7, existing `msb` adapter/mocks, `reconfig`/`prepare`/`vm` packages, real-runtime `msb` tests.

**Spec:** `.operator-shared/plans/2026-12-19-live-env-and-mount-modify.md`

## Global Constraints

- Env-only live path: `Modify` with `ModificationPolicyNoRestart`; daemon restart when the VM stays running; no destroy/create.
- Mount-only live path: `Modify` with `ModificationPolicyRestart`; stop/start same VM; report `VMBootStarted` so startup hooks, dockerd, and the daemon run.
- Mixed env+mount and every existing recreate trigger keep the recreate path; env/secret/agent-config fold as today, mount diff is shown.
- Managed mounts `/home/dev`, `/workspace`, `/tmp` are never touched; only extra configured bind mounts are patched. The mount decision uses strict mount readback (`ConfigMountsStrict`), which rejects unknown mount variants instead of skipping them.
- Desired effective env is image `ENV` over host env; never remove an image-defined key or secret placeholder.
- Persist only the applied fingerprint (`EnvState` or `MountState`) after a successful modify/verification; persist nothing on failure, except the set-only `PendingBootSetup` marker written as soon as a mount modify restarts an active VM (before verification); recreate persists all on `VMBootCreated`. Persist the matching durable pending marker with a fresh ownership token (`PendingDaemonRestart`/`PendingDaemonRestartToken` with an applied env change or a running-daemon stale no-op; `PendingBootSetup`/`PendingBootSetupToken` with an applied mount change that restarted/booted the VM) set-only, retry the set-only boot marker if the combined mount write fails, and clear it only after the daemon restart or boot-scoped setup succeeds and the persisted token still matches. `HomeStateSchema` bumps 7 -> 8 for the ownership tokens (version 7 pinned the two flags from the earlier branch state), restoring the version-7 pin to the flag-only set and adding a version-8 pinned set with both tokens.
- Live modify runs under the exclusive per-`(slug, agent)` `ensure-vm.lock`; re-resolve and verify the same VM identity. Client lease acquisition takes the same project-VM lock shared until the lease is locked, so it cannot race an exclusive check-plus-mutation.
- Failed live modify falls back to recreate only after a fresh error-returning `state.CountActiveClientsChecked` under the exclusive recreate lock confirms zero clients; with any client attached or an incomplete count (including one that attached after planning, and the alone-path fallback) it warns, clears the restart action, writes no fingerprint or new marker (the early set-only boot marker may already be set), and defers. A non-empty mount modify also re-checks the checked count under the apply lock before calling `Modify` and defers on any attached client or count error.
- Workdir has no launcher setting and stays `notModeled` with the fixed-`/workspace` reason. Do not implement live ports or secrets here.
- Use `make fmt`, `make lint`, and `-tags microsandbox_ffi_path` for package tests; final gate is `make check`.

## Review Focus

- **Image and secret env preservation:** a host env key removed while the image's Dockerfile `ENV` still defines it must remain in the VM environment; a secret placeholder must not disappear from future execs. Task 3/6 flow tests pin the patch and verification; Task 6 real-runtime tests pin reality.
- **Attached env fallback:** an env modify failure after the user chose "Restart server" must not recreate/destroy the VM, restart the daemon, or write an `EnvState` fingerprint; it warns and defers. Task 3/4/6 pin this.
- **Mount boot handling and empty delta:** a mirrored mount change must preserve the root disk and return `VMBootStarted`; an already-matching live mount with a stale fingerprint must skip `Modify`/stop-start but still write `MountState` without a pending boot-setup marker. Pending boot setup is durable before reconnect and survives reconnect/setup failure so the next launch runs hooks even when connected; strict mount readback rejects an unknown variant before state writes. Task 5 pins these.
- **Fingerprint and pending-marker ordering on failure:** readback failure, strict mount readback failure, modify error, plan conflict, or post-modify verification mismatch must leave `state.yaml` untouched; fallback recreate writes all desired fingerprints only on creation; an applied env/mount change writes its durable pending marker with the fingerprint and clears it only after a successful restart/setup. State remains unchanged for an attached-client deferral, including the fresh client count under the exclusive recreate lock immediately before destroy. Task 3/4/5/6 pin this.
- **Prompt and change visibility:** with attached clients, mounts use the keep/quit restart-VM prompt (no apply option), env daemon restarts use keep/quit/restart-server and keep skips the modify; mount + daemon agent-config keeps the restart intent without a second daemon prompt; alone warnings carry the action-specific wording and change list. Task 2 tests pin these.
- **Client leases and fail-closed counts:** an incomplete active-client count must defer both the mount restart and the fallback recreate; `AcquireClientLease` shares the project-VM lock so no lease can appear between the check and the mutation. Task 3/5/6 and the state client-lock tests pin the lock ordering and checked-count errors.
- **Marker ownership and boot-marker failure paths:** a newer launch's marker token survives an older launch's late clear; a mount modify on an active VM records the set-only boot marker before post-modify verification, keeps it across a failed combined write/reconnect, and a stale env no-op after a failed write still records the pending daemon restart. Task 4/5/6 pin these.

---

### Task 1: SDK modify env/mount projection, `ConfigEnv` readback, and strict mount readback

**Files:**
- Modify: `internal/sandbox/msb/config_values.go`
- Modify: `internal/sandbox/msb/translate.go`
- Modify: `internal/sandbox/msb/translate_test.go`
- Modify: `internal/sandbox/msb/configmounts.go`
- Modify: `internal/sandbox/msb/configmounts_test.go`
- Modify: `internal/sandbox/msb/sandbox.go`
- Modify: `internal/sandbox/msb/msb_test.go` (real-handle strict-readback adapter case if needed)
- Create: `internal/sandbox/msb/configenv.go`
- Create: `internal/sandbox/msb/configenv_test.go`
- Create: `internal/sandbox/msb/configenv_msb_test.go`
- Modify: `internal/sandbox/msb/msbtest/testmock.go`

**Interfaces:**
- Produces: `msb.ModifyOptions` fields `Env map[string]string`, `EnvRemove []string`, `Mounts map[string]MountConfig`, `MountsRemove []string`.
- Produces: `msb.SandboxConfigReader.ConfigEnv() (map[string]string, error)` and `msb.ParseConfigEnv(configJSON string) (map[string]string, error)`.
- Produces: `msb.SandboxConfigReader.ConfigMountsStrict() (map[string]MountConfig, error)` and `msb.ParseConfigMountsStrict(configJSON string) (map[string]MountConfig, error)`.
- Produces on `msbtest.MockSandboxHandle`: `Env map[string]string`, `EnvErr error`, `ConfigEnv()`, `MountsStrictErr error`, and `ConfigMountsStrict()` (returning `m.Mounts`/`m.MountsStrictErr`; existing lenient `ConfigMounts()` keeps `m.MountsErr`).

- [ ] **Step 1: Write the failing tests**

In `internal/sandbox/msb/translate_test.go`, extend `TestModifyOptionsProjectsFields`:

```go
want := msbSdk.ModifyOptions{
    CPUs: 4, MemoryMiB: 4096, RootDiskSizeMiB: 16384,
    Env: map[string]string{"A": "1"}, EnvRemove: []string{"B"},
    Mounts: map[string]msbSdk.MountConfig{
        "/data": mountConfig(Mount.Bind("/host", MountOptions{Readonly: true})),
    },
    MountsRemove: []string{"/old"},
    Policy: msbSdk.ModificationPolicyRestart,
}
got := modifyOptions(ModifyOptions{
    CPUs: 4, MemoryMiB: 4096, RootDiskSizeMiB: 16384,
    Env: map[string]string{"A": "1"}, EnvRemove: []string{"B"},
    Mounts: map[string]MountConfig{
        "/data": Mount.Bind("/host", MountOptions{Readonly: true}),
    },
    MountsRemove: []string{"/old"},
    Policy: ModificationPolicyRestart,
})
```

Keep the zero-options assertion; add a table test `TestParseConfigEnvDecodesSpecEnv` in `configenv_test.go` with: no `env` key -> empty non-nil map; two entries -> both; duplicate key -> last wins; malformed JSON/empty config -> error. Add `TestRealHandleConfigEnvRoundTrip` in `configenv_msb_test.go` (`//go:build msb`) creating an `alpine:3.20` detached sandbox with `msbSdk.WithEnv(map[string]string{"LIVE_ENV_PROBE":"yes"})`, resolving `sandboxHandleFrom`, and asserting `ConfigEnv()["LIVE_ENV_PROBE"] == "yes"`.

In `configmounts_test.go`, add `TestParseConfigMountsStrictRejectsUnknownType` asserting `ParseConfigMountsStrict` returns an error wrapping/identifying the unknown variant where `ParseConfigMounts` still skips it (keep `TestParseConfigMountsSkipsUnknownType`), plus a positive strict decode case equal to the lenient result for known variants, malformed JSON/guest-less error still failing, and duplicate-last-wins preserved. Add a mock test in `testmock_test.go` (or `msb_test.go`) that `ConfigMountsStrict()` returns `MountsStrictErr` while `ConfigMounts()` keeps using `MountsErr`.

- [ ] **Step 2: Run tests to confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/msb`
Expected: FAIL — `ModifyOptions` lacks fields, `ConfigEnv`/`ParseConfigEnv`/`ConfigMountsStrict`/`ParseConfigMountsStrict` undefined, drift test reports `Env`/`EnvRemove`/`Mounts`/`MountsRemove` unclassified/projected mismatch.

- [ ] **Step 3: Implement the seam additions**

Add the four fields to `msb.ModifyOptions` with a comment that zero leaves unchanged. In `translate.go`, move `Env`, `EnvRemove`, `Mounts`, `MountsRemove` from `modifyNotModeled` to `modifyProjected`; update the comment; project them in `modifyOptions` (`Mounts` via the existing `mountConfig` helper). Keep `Workdir` in `modifyNotModeled` with reason "the launcher sets the fixed /workspace workdir at creation; no setting changes it".

Add `ConfigEnv() (map[string]string, error)` to `SandboxConfigReader`. In `configenv.go`, decode the same envelope as `configmounts.go`:

```go
type persistedConfigEnv struct {
    Spec struct {
        Env []struct {
            Key   string `json:"key"`
            Value string `json:"value"`
        } `json:"env"`
    } `json:"spec"`
}
func ParseConfigEnv(configJSON string) (map[string]string, error)
```

Return `make(map[string]string, len(entries))`, assign in order (last wins), error on invalid/empty JSON. In `sandbox.go`, implement `func (w realSandboxHandle) ConfigEnv() (map[string]string, error)` returning `w.configErr` first then `ParseConfigEnv(w.configJSON)`. In `msbtest/testmock.go`, add `Env`/`EnvErr` and the method returning `m.Env, m.EnvErr`.

For strict mounts, factor the `ParseConfigMounts` loop into a shared decode helper with a strict flag (or a sibling `parseConfigMounts(configJSON string, strict bool)`): in strict mode an `errUnknownMountType` entry is returned as an error naming the unrecognized type (and guest path when present) instead of `continue`; all known variants, guest-less errors, last-duplicate-wins, and the managed-target ignore stay in the caller. Add `ConfigMountsStrict() (map[string]MountConfig, error)` to `SandboxConfigReader` and implement it on `realSandboxHandle` returning `w.configErr` first then `ParseConfigMountsStrict(w.configJSON)`; keep `ConfigMounts()`/`ParseConfigMounts` lenient for the existing degrade-tolerant consumers. Add the mock `ConfigMountsStrict()` returning `m.Mounts, m.MountsStrictErr`.

- [ ] **Step 4: Run tests to confirm pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/msb`
Expected: PASS (the `msb`-tagged round-trip test compiles; run it in Task 6 with KVM/runtime).

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/msb/config_values.go internal/sandbox/msb/translate.go internal/sandbox/msb/translate_test.go internal/sandbox/msb/configmounts.go internal/sandbox/msb/configmounts_test.go internal/sandbox/msb/sandbox.go internal/sandbox/msb/configenv.go internal/sandbox/msb/configenv_test.go internal/sandbox/msb/configenv_msb_test.go internal/sandbox/msb/msbtest/testmock.go internal/sandbox/msb/msb_test.go
git commit -m "feat(msb): project live env and mount modify options and read env"
```

### Task 2: Reconfig plan tiers and prompts

**Files:**
- Modify: `internal/sandbox/reconfig/plan.go`
- Modify: `internal/sandbox/reconfig/prompts.go`
- Modify: `internal/sandbox/reconfig/plan_test.go`
- Create: `internal/sandbox/reconfig/prompts_test.go`

**Interfaces:**
- Produces: `Plan.ModifyEnv bool`, `Plan.ModifyMounts bool`.
- Produces: `ApplyActions.ModifyEnv bool`, `ApplyActions.ModifyMounts bool`, `ApplyActions.FallbackRecreate bool`.
- Produces: `PromptRestartVM(ui termio.Prompter, changes []Change, n int) (string, error)` (keep/quit choices, message "Applying requires restarting the VM, which would disconnect %d active session(s).").
- Consumes: existing `warnAloneChange`, `PromptA`, `PromptB`.

- [ ] **Step 1: Write the failing tests**

In `plan_test.go`, add `TestPlanReconfigLiveModificationTiers` table covering:

```go
// env only, daemon agent -> ModifyEnv true, Recreate false, RestartDaemons true,
//   Changes contains changeLabelEnv with details.
// env only, DaemonlessAgent -> ModifyEnv true, RestartDaemons false.
// mounts only -> ModifyMounts true, Recreate false, RestartDaemons false,
//   Changes contains changeLabelBindMounts.
// mounts only + AgentConfig (daemon) -> ModifyMounts true, RestartDaemons true,
//   Changes contains only bind-mounts (agent-config change row suppressed so it
//   does not double-prompt; an empty mount delta still restarts the daemon).
// env + mounts + AgentConfig (daemon) -> Recreate true, ModifyEnv/ModifyMounts false,
//   Changes contains bind-mounts (env/agent config folded).
// secret changed -> Recreate true; env+secret remains folded (no env change row).
// image recreate + mounts -> Recreate true and bind-mounts row present.
// mounts + daemonless agent config -> Recreate false, ModifyMounts true, no NewSessionAgentConfig.
```

Add `TestResolveReconfigLiveActions` cases:
- `Plan{ModifyMounts:true, Changes:...}` alone -> `ApplyActions{ModifyMounts:true, FallbackRecreate:true}`, warning contains `"restarting the project VM"`.
- `Plan{ModifyMounts:true, RestartDaemons:true, Changes:...}` (mount + daemon agent config) alone -> `ApplyActions{ModifyMounts:true, Restart:true, FallbackRecreate:true}`.
- same with one other client, select keep -> empty actions; quit -> error; prompt message contains `"restarting the VM"` and change label, never a daemon prompt.
- `Plan{ModifyEnv:true, RestartDaemons:true, Changes:...}` alone -> `ApplyActions{ModifyEnv:true, Restart:true, FallbackRecreate:true}`, warning `"restarting the agent daemon"`.
- same with other client: select restart -> `ApplyActions{ModifyEnv:true, Restart:true}` (`FallbackRecreate:false`); keep -> empty; quit -> error.
- `Plan{ModifyEnv:true, RestartDaemons:false, Changes:...}` alone -> `ApplyActions{ModifyEnv:true, FallbackRecreate:true}` and warning; with other client -> `ApplyActions{ModifyEnv:true}` and no prompt (info line).
- existing `Plan{RestartDaemons:true}` alone/attached expectations updated for zero new fields; prompt message unchanged `"restarting the server"`.

`prompts_test.go`: `TestPromptRestartVM` asserts the message wording and keep/quit choices, and `TestPromptAUnchanged` asserts `"rebuilding the VM"`.

- [ ] **Step 2: Run tests to confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/reconfig`
Expected: FAIL — fields/prompt missing; old mounts/env recreate expectations fail.

- [ ] **Step 3: Implement plan and resolution**

In `PlanReconfig`, remove the mounts `addRecreate` and rename `applyEnvSecretRecreate` to `applySecretRecreate(flags)` (secrets only). After existing recreate triggers:

```go
if !d.Recreate {
    d.applySecretRecreate(flags)
}
if flags.Mounts.Changed {
    mountChange := settingChange(changeLabelBindMounts, valuesChangedNote, flags.Mounts)
    if d.Recreate || flags.Env.Changed {
        d.addRecreate(mountChange)
    } else {
        d.ModifyMounts = true
        d.Changes = append(d.Changes, mountChange)
    }
}
if !d.Recreate && flags.Env.Changed {
    d.ModifyEnv = true
    d.Changes = append(d.Changes, settingChange(changeLabelEnv, valuesChangedNote, flags.Env))
    if !flags.DaemonlessAgent {
        d.RestartDaemons = true
    }
}
if !d.Recreate && len(flags.AgentConfig) > 0 {
    if flags.DaemonlessAgent {
        if !d.ModifyMounts {
            d.NewSessionAgentConfig = flags.AgentConfig
        }
    } else {
        d.RestartDaemons = true
        if !d.ModifyMounts {
            d.Changes = append(d.Changes, Change{Label: changeLabelAgentConfig, Details: flags.AgentConfig})
        }
    }
}
```

In `prompts.go`, share the VM prompt body between `PromptA` (verb "rebuilding the VM") and `PromptRestartVM` (verb "restarting the VM"). In `ResolveReconfig`, resolve in order: `Recreate` (unchanged); `ModifyMounts` (alone warn `"restarting the project VM"` + `ApplyActions{ModifyMounts:true, Restart: plan.RestartDaemons, FallbackRecreate:true}`; attached use `PromptRestartVM`, keep/quit only, no apply action and no daemon prompt even when `RestartDaemons` is set); then `RestartDaemons || ModifyEnv` (alone warn action `"restarting the agent daemon"` or `"updating environment variables for new commands"` for daemonless env, return `ModifyEnv/ Restart` with `FallbackRecreate: plan.ModifyEnv`; attached daemonless env logs one info line and applies with no prompt; attached daemon uses `PromptB`, restart returns `ModifyEnv`/`Restart` with `FallbackRecreate:false`, keep skips the modify); then `NewSessionAgentConfig` info line unchanged.

- [ ] **Step 4: Run tests to confirm pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/reconfig`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/reconfig/plan.go internal/sandbox/reconfig/prompts.go internal/sandbox/reconfig/plan_test.go internal/sandbox/reconfig/prompts_test.go
git commit -m "feat(reconfig): add live env and mount modification tiers"
```

### Task 3: VM live-modify framework and live env path

**Files:**
- Modify: `internal/sandbox/vm/vm_lifecycle.go`
- Create: `internal/sandbox/vm/live_modify.go`
- Create: `internal/sandbox/vm/live_modify_test.go`
- Create: `internal/sandbox/vm/live_modify_flow_test.go`

**Interfaces:**
- Produces: `type LiveModifyKind uint8` with `LiveModifyNone`, `LiveModifyEnv`, `LiveModifyMounts`; `func (k LiveModifyKind) label() string`.
- Produces: `type LivePending uint8` with `LivePendingNone`, `LivePendingDaemonRestart`, `LivePendingBootSetup`.
- Produces on `vm.ProjectVMCreation`: `LiveModify LiveModifyKind`, `FallbackRecreate bool`, `HasDaemon bool`, `WriteLiveState func(LiveModifyKind, LivePending) error`, `OnLiveModifyDeferred func()`.
- Produces helpers: `freshProjectVMHandle(ctx, creation, name) (msb.SandboxHandle, error)`, `sameVMHandle(existing, fresh msb.SandboxHandle) bool`, `buildEnvModifyOptions(liveEnv, desired map[string]string) (msb.ModifyOptions, bool)`.
- Consumes: `msb.ModifyOptions` env fields and `ConfigEnv` from Task 1.

- [ ] **Step 1: Write the failing tests**

In `live_modify_test.go`:

```go
func TestBuildEnvModifyOptionsAddsChangesAndRemovesMissingKeys(t *testing.T) {
    live := map[string]string{"A": "old", "B": "gone", "IMG": "i"}
    desired := map[string]string{"A": "new", "C": "added", "IMG": "i"}
    got, changed := buildEnvModifyOptions(live, desired)
    // want changed true; got.Policy == NoRestart;
    // got.Env == {"A":"new","C":"added"}; got.EnvRemove == ["B"].
}
func TestBuildEnvModifyOptionsNoChanges(t *testing.T) { /* changed false, empty Env/EnvRemove */ }
func TestSameVMHandleMatchesIDThenName(t *testing.T) { /* IDs both nonempty compare; fallback names */ }
```

In `live_modify_flow_test.go`, drive `EnsureProjectVM` with `ProjectVMCreation{Existing: existing, LiveModify: LiveModifyEnv, ...}` and a `MockMsbClient` whose `GetSandboxFn` returns pre/post fresh handles:

- running VM + env change: pre fresh status running, `ConfigEnv` old, `Modify` records options; post fresh `ConfigEnv` desired, `ConnectSb` connected; assert no `Destroy`/`CreateSandbox`; pre `ModifiedOptions` has `PolicyNoRestart`, `Env` desired changes, `EnvRemove`; boot `VMBootConnected`; `WriteLiveState` called with `(LiveModifyEnv, LivePendingDaemonRestart)` (or `LivePendingNone` for a daemonless agent). An active daemon VM whose live env already matches (stale fingerprint) skips `Modify` but still writes `(LiveModifyEnv, LivePendingDaemonRestart)`. A starting VM follows the same active-status rule and records `PendingDaemonRestart` and `VMBootStarted` for a mount restart.
- stopped VM: pre status stopped; modify + post fresh `StartSb`; boot `VMBootStarted`; no destroy/create; `WriteLiveState` pending is `LivePendingNone` (fresh boot starts the daemon with the new env).
- modify error with `FallbackRecreate:true` and fresh `CountActiveClientsChecked == 0` in the exclusive recreate block: the `recreating the project VM` warning is emitted only after that zero-client check, then `Destroy` called and `CreateSandbox` called, boot `VMBootCreated`, `WriteLiveState` not called by the failed live path.
- modify error with `FallbackRecreate:true` and a client attached after `applyLiveModify` released its exclusive lock and before `EnsureProjectVM` acquires the exclusive recreate lock (drive the lock seam so the second acquisition observes the client lease): the re-check inside the recreate block before `destroyProjectVMHandle` sees the fresh count > 0 and defers — `OnLiveModifyDeferred` called, no destroy/create, existing VM connected/started, boot `VMBootConnected`, state untouched, warning contains `deferring` and does **not** contain `recreating the project VM`. This test must exercise the lock acquisition that guards the destroy, not the earlier live-modify lock.
- modify error with `FallbackRecreate:true` and an incomplete checked count (unreadable clients directory/entry): fails closed with the same deferral, no destroy/create, warning contains `deferring` and not `recreating the project VM`.
- `AcquireClientLease` while the project-VM lock is held exclusively blocks until release (state client-lock test), proving no lease can appear between the count and the mutation.
- modify error with `FallbackRecreate:false`: `OnLiveModifyDeferred` called, no destroy/create, post/connect existing VM returned, boot `VMBootConnected`, warning contains `deferring`.
- plan conflicts with nil error: treated as failure (fallback/defer path above).
- live env already equals desired (stale fingerprint) on an active daemon VM: no `Modify` call, `WriteLiveState` called with pending `LivePendingDaemonRestart`, VM connected; daemonless and stopped/fresh-boot exceptions keep `LivePendingNone` (preserving any existing marker).
- `ConfigEnv` read error: live failure with fallback/defer, no Modify call.
- state callback error: warns and still returns success (no fallback).

- [ ] **Step 2: Run tests to confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm`
Expected: FAIL — `LiveModifyKind`/fields/functions undefined.

- [ ] **Step 3: Implement framework and env apply**

Add the `ProjectVMCreation` fields and in `EnsureProjectVM`, before the shared-lock fast path:

```go
fallbackFromLive := false
var fallbackFailure error
if found && !creation.Options.Recreate && creation.LiveModify != LiveModifyNone {
    outcome, sb, boot, failure, err := applyLiveModify(ctx, creation, name)
    if err != nil { return nil, VMBootConnected, err }
    switch outcome {
    case liveModifyApplied, liveModifyDeferred:
        return sb, boot, nil
    case liveModifyFallback:
        creation.Options.Recreate = true
        fallbackFromLive = true
        fallbackFailure = failure
    }
}
// ... EnsureInstalled, then reacquire projectVMLock exclusively ...
if found {
    if fallbackFromLive {
        active, countErr := state.CountActiveClientsChecked(creation.Key)
        if countErr != nil || active > 0 {
            creation.UI.Warnf("live %s update failed: %v; keeping the current VM and deferring the change", creation.LiveModify.label(), fallbackFailure)
            creation.OnLiveModifyDeferred()
            sb, boot, err := resolveExistingVM(ctx, creation.Existing, creation.Options, name, creation.UI, spin)
            return sb, boot, err
        }
        creation.UI.Warnf("live %s update failed: %v; recreating the project VM", creation.LiveModify.label(), fallbackFailure)
    }
    // destroyProjectVMHandle, then create the new VM as today
}
```

In `live_modify.go`, define the outcome enum and implement `applyLiveModify`: take `projectVMLock(creation.Seams)(creation.Key)` exclusively; resolve a fresh handle by name and require `sameVMHandle(creation.Existing, fresh)`; dispatch `LiveModifyEnv`; on any failure use a shared `liveFailure` helper. `applyLiveModify` returns the failure reason alongside its outcome (e.g. a `failure error` result) so `EnsureProjectVM` can report it. When `FallbackRecreate` is true, the helper does **not** warn yet: it returns `liveModifyFallback` with the failure reason, deferring both the attached-client re-check and the `live %s update failed: %v; recreating the project VM` warning to `EnsureProjectVM`'s exclusive recreate block, under the lock that guards the destroy and only in the `CountActiveClients == 0` branch immediately before `destroyProjectVMHandle`. A deferred fallback therefore emits only the deferral warning, never a premature recreate warning. When `FallbackRecreate` is false, or for any deferral, `liveFailure` warns `live %s update failed: %v; keeping the current VM and deferring the change`, calls `OnLiveModifyDeferred`, connects/starts `creation.Existing` via `resolveExistingVM` under the current live-modify lock, and returns `liveModifyDeferred`, leaving fingerprints and pending markers untouched. No client count is read under this first lock: it does not guard the fallback destroy.

Env path: read `fresh.ConfigEnv()`; compute `desired := buildProjectVMEnv(creation.Env.Vars, creation.Image.Env)`; `opts, changed := buildEnvModifyOptions(liveEnv, desired)`; when changed call `fresh.Modify(ctx, opts)` and treat error or `plan != nil && len(plan.Conflicts)>0` as failure; re-resolve a fresh handle with `sameVMHandle`, re-read `ConfigEnv`, and require `maps.Equal(got, desired)` or fail; invoke `WriteLiveState(LiveModifyEnv, pending)` if non-nil and warn `persisting live %s state: %v (continuing)` using `LiveModifyEnv.label()` on error. `pending` is `LivePendingDaemonRestart` whenever `creation.HasDaemon` and the VM was already active at the fresh read (`msb.IsSandboxActive(originalStatus)`), including a stale-fingerprint no-op, otherwise `LivePendingNone` (daemonless or stopped/fresh-boot). Then call `resolveExistingVM(ctx, verified, creation.Options, name, creation.UI, nil)` and return `liveModifyApplied` with its `sb, boot`.

`buildEnvModifyOptions` sets `Policy: ModificationPolicyNoRestart`, adds only differing/absent desired keys to `Env`, and sorts live keys absent from desired into `EnvRemove`; with no diff return zero-ish options and `changed=false`.

- [ ] **Step 4: Run tests to confirm pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/vm/vm_lifecycle.go internal/sandbox/vm/live_modify.go internal/sandbox/vm/live_modify_test.go internal/sandbox/vm/live_modify_flow_test.go
git commit -m "feat(vm): apply live env changes without recreating the project VM"
```

### Task 4: Prepare decision plumbing, pending markers, and live state writers

**Files:**
- Modify: `internal/sandbox/state/state.go`
- Modify: `internal/sandbox/prepare/reconfig.go`
- Modify: `internal/sandbox/prepare/prepare.go`
- Modify: `internal/sandbox/prepare/run_envstate.go`
- Modify: `internal/sandbox/vm/setup_sandbox.go`
- Modify: `internal/sandbox/vm/setup_sandbox_flow_test.go` (existing `SetUpSandbox` call sites for the new `pendingBootSetup` argument)
- Modify: `internal/sandbox/prepare/reconfig_test.go`
- Modify: `internal/sandbox/prepare/prepare_test.go`
- Modify: `internal/sandbox/prepare/run_envstate_test.go`
- Modify: `internal/sandbox/vm/setup_sandbox_flow_test.go`

**Interfaces:**
- Produces on `state.HomeState`: `PendingDaemonRestart bool` (`yaml:"pending_daemon_restart,omitempty"`), `PendingDaemonRestartToken string` (`yaml:"pending_daemon_restart_token,omitempty"`), `PendingBootSetup bool` (`yaml:"pending_boot_setup,omitempty"`), `PendingBootSetupToken string` (`yaml:"pending_boot_setup_token,omitempty"`); bump `HomeStateSchema` 7 -> 8 (restore the version-7 pin to the flag-only set) and add the version-8 pinned field set including both tokens in `schema_test.go`.
- Produces on `prepare.reconfigDecision`: `ModifyEnv bool`, `ModifyMounts bool`, `FallbackRecreate bool`.
- Produces in `prepare`: `persistEnvState(k, env, pendingDaemonRestart) (token string, err error)`, `persistMountState(k, mount, pendingBootSetup) (token string, err error)`, and `persistPendingBootSetup(k) (token string, err error)` (set-only; they never clear an existing marker and each stamps a fresh ownership token). Add `vm.PendingFollowUps` (`DaemonRestartToken`, `BootSetup`, `BootSetupToken`) threaded from planning/state and updated by the live state callbacks.
- Produces in `vm` (unexported): `clearPendingDaemonRestart(k state.Key, token string) error` and `clearPendingBootSetup(k state.Key, token string) error`, called by `vm.SetUpSandbox` via `state.WithHomeState`; each clears only when the persisted marker token equals the owned token; clearing is owned by `vm`, not `prepare`.
- Consumes: `reconfig.ApplyActions` from Task 2 and the `vm.ProjectVMCreation` live fields from Task 3 (`LiveModify`, `FallbackRecreate`, `HasDaemon`, `WriteLiveState`, `OnLiveModifyDeferred`).

- [ ] **Step 1: Write the failing tests**

In `run_envstate_test.go`, add tests: existing state with all fingerprints -> `persistEnvState(..., true)` changes only `EnvState` and sets `PendingDaemonRestart` with a fresh token, preserving secret/network/mount/home/image and `PendingBootSetup`; `persistEnvState(..., false)` changes only `EnvState` and preserves an existing `PendingDaemonRestart` and token; `persistMountState(..., true)` changes only `MountState` and sets `PendingBootSetup` with a fresh token, preserving env/secret/network/home/image and `PendingDaemonRestart`; `persistMountState(..., false)` preserves an existing `PendingBootSetup` and token; `persistPendingBootSetup` sets only `PendingBootSetup` and token, leaving `MountState` untouched; missing state is a no-op; corrupt state returns an error. In `schema_test.go`, keep schema 7 pinned with only the two pending flags and pin schema 8 with both flags and token fields. In `reconfig_test.go`, add tests through `resolveReconfigDecision` asserting `ModifyEnv`/`ModifyMounts`/`FallbackRecreate` carry the actions' values and that a persisted `PendingDaemonRestart` schedules `decision.Restart` when the VM is not recreated, `HasDaemon` is true, and fingerprints are current (and neither daemonless nor recreated plans keep it). In `setup_sandbox_flow_test.go`, add cases that the `vm` clear helpers clear only their own marker and matching token while leaving a newer token untouched, that a daemon restart or fresh daemon start success clears `PendingDaemonRestart`, a provisioning/restart/daemon failure leaves it set, a successful boot-scoped setup clears `PendingBootSetup`, a setup failure leaves it set, a superseded launch's token leaves a newer marker set, and `pendingBootSetup` on a connected VM runs hooks/dockerd/daemon setup. In `prepare_test.go`, update the three direct `ensureVMStage` calls and the `ensureVMStageWithKeepAlive` wrapper/call sites for the pointer `plan` parameter, update `setupSandboxStage` calls for the threaded follow-ups, assert the live-state callbacks set matching markers/tokens, retry the set-only boot marker when the combined mount write fails, and assert an `OnLiveModifyDeferred` restart clear propagates from the wrapper to `setupSandboxStage`.

- [ ] **Step 2: Run tests to confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare ./internal/sandbox/vm`
Expected: FAIL — fields/helpers undefined.

- [ ] **Step 3: Implement plumbing and writers**

Add the two pending flags and their ownership-token fields to `state.HomeState`, bump `HomeStateSchema` to 8 (version 7 pinned the flags from the earlier branch state; restore its flag-only pin), and add the version-8 pinned schema field set with all four fields. Add the three fields to `reconfigDecision` and populate `ModifyEnv`/`ModifyMounts`/`FallbackRecreate` from `ResolveReconfig` actions in `resolveReconfigDecision`; honor a persisted `hs.PendingDaemonRestart` when the agent has a daemon and the plan does not recreate by setting `decision.Restart = true` (the restart was already authorized when the change applied, so it retries without a new change prompt), while daemonless and fresh-boot paths do not schedule a pending restart. In `run_envstate.go`:

```go
func persistEnvState(k state.Key, env state.EnvState, pendingDaemonRestart bool) (string, error) {
    token := ""
    if pendingDaemonRestart { token = newPendingMarkerToken() }
    wrote := false
    err := state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
        if !exists { return false, nil }
        cur.EnvState = env
        if pendingDaemonRestart {
            cur.PendingDaemonRestart = true
            cur.PendingDaemonRestartToken = token
        }
        wrote = true
        return true, nil
    })
    if !wrote { return "", err }
    return token, err
}
func persistMountState(k state.Key, mount state.MountState, pendingBootSetup bool) (string, error) {
    // mirror env: set MountState, and when pendingBootSetup set
    // PendingBootSetup + PendingBootSetupToken to a fresh token
}
func persistPendingBootSetup(k state.Key) (string, error) {
    // set-only PendingBootSetup + fresh token, leaving MountState untouched
}
```

The `pending=false` case must not clear an already-persisted marker or its token: only `vm.SetUpSandbox`'s clear helpers do, after the corresponding step succeeds and with the owned token. Initialize `reconfigPlan.followUps` from the persisted marker tokens at planning; update it when a live state write installs a new token; on a failed combined mount write retry the set-only marker so the boot obligation survives a failed reconnect.

Change both `ensureVMStage` and `ensureVMStageWithKeepAlive` to take `plan *reconfigPlan` (update the `PrepareSandbox` call at `prepare.go:333-335` to `&plan` and the wrapper's own call to `ensureVMStage` to pass the same pointer). The wrapper takes the plan by value today, so without this change `OnLiveModifyDeferred`'s `plan.decision.Restart = false` mutation would be lost and `setupSandboxStage` would still see the stale restart flag. The end-to-end prepare flow test `TestPrepareSandboxAttachedLiveEnvFailureDefersWithoutRestart` asserts the deferred callback's restart clear reaches `setupSandboxStage` (no daemon restart) through the wrapper. Pass to `vm.ProjectVMCreation`: `LiveModify` mapped from `plan.decision.ModifyEnv`/`ModifyMounts` to `vm.LiveModifyEnv`/`vm.LiveModifyMounts` (`vm.LiveModifyNone` otherwise); `FallbackRecreate: plan.decision.FallbackRecreate`; `HasDaemon: !isDaemonless(opts.ResolvedAgent)`; `WriteLiveState` selecting `persistEnvState(session.key, home.fingerprints.Env, pending == vm.LivePendingDaemonRestart)` or `persistMountState(session.key, home.fingerprints.Mount, pending == vm.LivePendingBootSetup)` by kind; `OnLiveModifyDeferred: func() { plan.decision.Restart = false }`.

Thread `preparedHome` (or a `pendingBootSetup bool` derived from it) into `setupSandboxStage` and update its `PrepareSandbox` call at `prepare.go:340`, because `setupSandboxStage` currently has no `home` parameter. Read the initial marker/tokens and the live-updated follow-ups from `plan.followUps` and pass `vm.PendingFollowUps` into `vm.SetUpSandbox`; adding that argument requires updating the parameter list and the existing ~16 calls in `internal/sandbox/vm/setup_sandbox_flow_test.go` (plus any direct `setupSandboxStage` test calls in `prepare_test.go`). Change `SetUpSandbox` so `restartDaemons` reports success internally instead of swallowing a failure (still warning and continuing attach on failure), and run boot-scoped setup (startup hooks, dockerd, fresh daemon start) when `boot.Booted() || pendingBootSetup` even if `boot == VMBootConnected`. Guard the restart early-return branch with `!pending.BootSetup` (`if restart && !boot.Booted() && !pending.BootSetup`), so a connected launch carrying `PendingBootSetup` runs the boot-scoped path — startup hooks, dockerd, and a fresh daemon start — instead of returning early through the daemon-restart branch. A mount plus daemon agent-config plan keeps `RestartDaemons`, and the empty-delta mount path stays connected so that restart runs.

Make `vm.SetUpSandbox` the single owner of clearing pending markers: add unexported `clearPendingDaemonRestart(k, token)`/`clearPendingBootSetup(k, token)` in `vm/setup_sandbox.go` using `state.WithHomeState` (clear the flag and token only when the persisted marker token equals the owned token, preserving every other field and any newer marker), and call them from `SetUpSandbox`, not from `prepare`:
- clear `PendingDaemonRestart` after a daemon restart succeeds or a fresh daemon start succeeds on a booted/pending-boot-setup path; leave it set if provisioning or restart/start failed (and do not write it for daemonless agents).
- clear `PendingBootSetup` after boot-scoped setup actually ran (booted or pending-boot-setup path) and completed successfully; leave it set on any setup error, including provisioning failure and a failed `resolveExistingVM` before setup is reached (Task 5).

No completion signal or prepare-side clearing is added; `setup_sandbox_flow_test.go` observes the state transactions directly, and `prepare.setupSandboxStage` only passes `pendingBootSetup` in.

- [ ] **Step 4: Run tests to confirm pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare ./internal/sandbox/vm`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/state/state.go internal/sandbox/prepare/reconfig.go internal/sandbox/prepare/prepare.go internal/sandbox/prepare/run_envstate.go internal/sandbox/vm/setup_sandbox.go internal/sandbox/vm/setup_sandbox_flow_test.go internal/sandbox/prepare/reconfig_test.go internal/sandbox/prepare/prepare_test.go internal/sandbox/prepare/run_envstate_test.go
git commit -m "feat(prepare): carry live intents and pending restart markers"
```

### Task 5: VM mount live-modify path

**Files:**
- Modify: `internal/sandbox/vm/live_modify.go`
- Modify: `internal/sandbox/vm/live_modify_test.go`
- Modify: `internal/sandbox/vm/live_modify_flow_test.go`

**Interfaces:**
- Consumes: live-modify framework, outcome/failure/def normal helpers, `freshProjectVMHandle`, `sameVMHandle`, `WriteLiveState`, `MarkPendingBootSetup`, `LivePendingBootSetup` from Task 3, strict `ConfigMountsStrict` from Task 1, and `state.CountActiveClientsChecked`.
- Produces helpers: `buildMountModifyOptions(live map[string]msb.MountConfig, desired mounts.Mounts) (msb.ModifyOptions, bool, error)`, `isManagedMountTarget(target string) bool`, `bindMountMatches(live, desired msb.MountConfig) bool`, and `guardMountRestartClients` (checked active-client re-check under the apply lock).

- [ ] **Step 1: Write the failing tests**

In `live_modify_test.go`:

```go
func TestBuildMountModifyOptionsAddsReplacesRemoves(t *testing.T) {
    live := map[string]msb.MountConfig{
        "/home/dev": msb.Mount.Named("home", msb.MountOptions{}),
        "/workspace": msb.Mount.Bind("/repo", msb.MountOptions{}),
        "/tmp": msb.Mount.Tmpfs(msb.TmpfsOptions{}),
        "/a": msb.Mount.Bind("/old", msb.MountOptions{}),
        "/b": msb.Mount.Bind("/gone", msb.MountOptions{Readonly: true}),
    }
    desired := mounts.Mounts{
        "/a": {Source: "/new", Readonly: true},
        "/d": {Source: "/added"},
    }
    // want Mounts {"/a": Bind("/new", Readonly:true), "/d": Bind("/added")};
    // MountsRemove ["/b"]; PolicyRestart; managed targets absent; changed true.
}
func TestBuildMountModifyOptionsRejectsNonBindExtra(t *testing.T) { /* Named /data -> error */ }
func TestBuildMountModifyOptionsEmptyDelta(t *testing.T) { /* matching -> changed false */ }
```

In `live_modify_flow_test.go`:

- running VM mount change: pre fresh status running with live mounts old + managed; strict readback succeeds; Modify succeeds; post fresh strict readback desired; assert no destroy/create; pre `ModifiedOptions` has `PolicyRestart`, expected `Mounts`/`MountsRemove`; boot `VMBootStarted` even if post `ConnectOrStart` returns connected; `MarkPendingBootSetup` is called after Modify success and before post-modify verification; `WriteLiveState(LiveModifyMounts, LivePendingBootSetup)` called once before reconnect.
- stopped VM mount change: pre status stopped; modify succeeds (no early `MarkPendingBootSetup` before verification); post fresh `StartSb` -> boot `VMBootStarted`; no destroy/create; `WriteLiveState` pending is `LivePendingBootSetup`.
- empty delta running: no `Modify`, no `MarkPendingBootSetup`, boot `VMBootConnected`, `WriteLiveState(LiveModifyMounts, LivePendingNone)` called (does not set/clear an existing boot-setup marker).
- reconnect failure after a changed mount modify: `MarkPendingBootSetup` was called before verification and `WriteLiveState` was already called with `LivePendingBootSetup` before `resolveExistingVM`, so the marker is retained for the next launch even though the run returns the reconnect error.
- combined state-write failure on a changed running mount modify: `MarkPendingBootSetup` happened first, `WriteLiveState` error warns and continues, the set-only marker retry persists the boot obligation, and a reconnect failure still leaves the next launch honoring it; a marker-write failure also warns and continues.
- attached client check under the apply lock before `Modify`: an active client lease or an incomplete `CountActiveClientsChecked` count defers the mount modify with no `Modify`, no `MarkPendingBootSetup`, no `WriteLiveState`, no destroy/create, and no recreate warning; a client cannot acquire a lease because `AcquireClientLease` takes the project-VM lock shared (state test).
- strict `ConfigMountsStrict` error (unknown mount type) or non-bind extra: no Modify, no `WriteLiveState`, fallback/defer per config (mount alone uses fallback only when the fresh checked count in `EnsureProjectVM`'s exclusive recreate block, immediately before destroy, is zero; an incomplete count fails closed).
- post-modify mount verification mismatch: treated as failure and falls back/defer; on an active VM the earlier set-only `PendingBootSetup` marker remains (no `WriteLiveState` callback).

- [ ] **Step 2: Run tests to confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm`
Expected: FAIL — mount helper/case missing.

- [ ] **Step 3: Implement mount path**

`buildMountModifyOptions` builds `msb.Mount.Bind(m.Source, msb.MountOptions{Readonly: m.Readonly})` for each desired mount, ignores managed targets in live (`/home/dev`, `/workspace`, `/tmp`), errors if a non-managed live mount is not `msb.MountKindBind`, compares bind source/access/flags to decide replacement (`Mounts`), and sorts removed live non-managed targets into `MountsRemove`; set `Policy: msb.ModificationPolicyRestart`.

Add the `LiveModifyMounts` case to `applyLiveModify`: read `fresh.ConfigMountsStrict()` (not the lenient `ConfigMounts()`, so an unknown mount variant is an error rather than silently omitted); any readback error rejects the check before building options or writing state and goes through `liveFailure` (fallback subject to the fresh attached-client re-check). Capture `originalStatus := fresh.Status()`; if `changed`, re-check `state.CountActiveClientsChecked` under the apply lock before `Modify` and defer through `OnLiveModifyDeferred`/`resolveExistingVM` on an active client or count error (no Modify, no state writes, no fallback); then call `fresh.Modify`, treat error/conflicts as failure, and as soon as it returns changed on an active VM (`msb.IsSandboxActive(originalStatus)`) call `MarkPendingBootSetup` (set-only marker, warn on error and continue) before re-resolving a fresh handle and re-reading mounts with `ConfigMountsStrict()`, require `buildMountModifyOptions(postMounts, desired)` to return `changed == false` and no error. Before reconnecting, invoke `WriteLiveState(LiveModifyMounts, LivePendingBootSetup)` with the same warning-on-error rule (`LiveModifyMounts.label()` is `"mount"`); then connect/start the verified handle via `resolveExistingVM`. If `resolveExistingVM` fails, return the error with the `PendingBootSetup` marker (set-only and/or combined) already durable (no rollback, no fingerprint clear), so the next launch honors the marker and runs boot setup even when the VM is running and the fingerprint is current. If `changed && msb.IsSandboxActive(originalStatus) && boot == VMBootConnected`, force `boot = VMBootStarted` (the Modify stop/start booted the VM); return `liveModifyApplied`. With `changed == false`, skip `Modify` and the post readback, invoke `WriteLiveState(LiveModifyMounts, LivePendingNone)` (persisting `MountState` without setting or clearing `PendingBootSetup`), and return the normal connect/start boot.

- [ ] **Step 4: Run tests to confirm pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/vm/live_modify.go internal/sandbox/vm/live_modify_test.go internal/sandbox/vm/live_modify_flow_test.go
git commit -m "feat(vm): apply extra-mount changes with Modify stop/start"
```

### Task 6: Prepare end-to-end flow tests and real-runtime verification

**Files:**
- Modify: `internal/sandbox/prepare/prepare_sandbox_flow_test.go`
- Modify: `internal/sandbox/prepare/reconfig_test.go` (if harness fixture needs live env/mount setup)
- Create: `internal/sandbox/msb/live_modify_msb_test.go` (`//go:build msb`)
- Modify: `internal/sandbox/msb/configports_msb_test.go` only if shared real-runtime helpers are needed; otherwise keep the new tests self-contained.

**Interfaces:**
- Consumes all previous tasks' exported/unexported test seams.
- Produces verification of the full decision → ensure → setup path and the real runtime semantic contract.

- [ ] **Step 1: Write the failing flow tests**

In `prepare_sandbox_flow_test.go`, add/extend tests using the existing prepare flow harness:

- env-only change against a running VM: `Modify` receives `PolicyNoRestart` with expected env diff; no `Destroy`/`CreateSandbox`; daemon restart path is exercised (force-restart daemon mock); `EnvState` and `PendingDaemonRestart` (with token) are written before setup and the marker is cleared only after the restart succeeds, other fingerprints/home fields preserved. A failed provisioning/restart leaves `PendingDaemonRestart` set and the next launch retries the restart with current fingerprints. A failed live state write followed by a stale no-op retry writes `PendingDaemonRestart`; when that retry's restart also fails, the next launch still schedules the restart. A late older launch's clear leaves a newer launch's marker token intact.
- mount-only change against an active VM: `Modify` receives `PolicyRestart` with expected mount patch; no destroy/create; the set-only `PendingBootSetup` marker is written before verification and before reconnect; boot setup runs (mock startup hook/daemon setup) and clears `PendingBootSetup` only after setup completes with its owned token. A failed combined state write still retains the retried set-only marker; a failed reconnect/setup leaves the marker and the next launch runs startup hooks even with the VM running and fingerprint current. A boot-scoped provisioning failure leaves both pending markers set; a persisted `PendingDaemonRestart` does not override a keep-deferred new env/mount change. A mount client re-check defers on an attached lease or incomplete count; an incomplete count fails closed before fallback recreate.
- mixed env+mount: still destroys/creates and persists all fingerprints on `VMBootCreated`.
- modify failure alone: falls back to recreate, emitting the `recreating the project VM` warning only after the fresh zero-client check in the exclusive recreate block, and persists all desired fingerprints after creation; modify failure with `FallbackRecreate:false` (attached env case), or with a client attached after the failed live-modify lock is released and before the exclusive recreate lock's fresh client check immediately before destroy: `state.yaml` unchanged, no destroy/create, no `recreating the project VM` warning, and `plan.decision.Restart` cleared so setup does not restart the daemon. The race test mounts the client lease while the recreate lock is contended so it exercises the lock acquisition that actually destroys.
- unknown live mount entry in strict readback: rejects the live mount check before writing `MountState`/`PendingBootSetup` and falls back or defers.
- stale fingerprint with already-matching live env/mount: no recreate and no stop/start; fingerprint is repaired without setting a new pending marker.

In `live_modify_msb_test.go` (`//go:build msb`), use `msbtest/runtime.EnsureIsolatedRuntime(t)` and the real SDK/adapter:

- `TestLiveEnvModifyUpdatesFutureExec`: create a detached sandbox with env `LIVE_ENV=old`; use `handle.Modify(ModifyOptions{Env: map[string]string{"LIVE_ENV":"new"}, Policy: ModificationPolicyNoRestart})`; assert a new `Shell` command prints `new` (the `Shell` API merges the sandbox env; use `printf '%s' "$LIVE_ENV"`).
- `TestRestartMountModifyPreservesSandboxAndRootDisk`: create sandbox with a host temp dir mounted at `/data`; write a sentinel file under `/persist` via the SDK FS/Exec as root; `Modify` with `Mounts["/data"]` (or replace) and `MountsRemove` using `ModificationPolicyRestart`; assert the same sandbox ID remains, the new mount content is visible, a removed mount path is gone, and the root-disk sentinel still exists after the stop/start.
- `TestLiveEnvModifyRemovesHostKeyKeepingSecretPlaceholder`: create a sandbox with a host env key shared with a secret; remove the host key live and assert persisted `spec.env` drops it while a future `Shell` still sees the secret placeholder.
- `TestLiveModifyRefusalLeavesSandboxUnchanged`: issue a refused modification (removing a sandbox-owned mount) and assert an error or plan conflict with persisted env and future `Shell` env unchanged.
- Use the existing real-runtime cleanup pattern (`t.Cleanup` remove), and keep these tests out of the default suite via the `msb` tag; run them in the final verification step where KVM/runtime is available.

- [ ] **Step 2: Run the failing targeted tests**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare`
Expected: FAIL until the flow harness expectations/fields are wired; after previous tasks are complete, failures point to missing end-to-end wiring.

- [ ] **Step 3: Implement test harness/fixes only as needed**

Address any integration gaps found by the flow tests without changing the contracts from Tasks 1–5: update mocks/fixtures for `ConfigEnv`/`ModifyOptions`; ensure the existing daemon-restart mock observes the env path; keep the `msb` test helpers self-contained. Do not add live behavior for ports/secrets/workdir.

- [ ] **Step 4: Run tests to confirm pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare ./internal/sandbox/vm ./internal/sandbox/reconfig ./internal/sandbox/msb`
Expected: PASS. Real-runtime verification: `make test-msb` on a KVM host (or run the new `msb`-tagged tests through the matching suite entry point).

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/prepare/prepare_sandbox_flow_test.go internal/sandbox/prepare/reconfig_test.go internal/sandbox/msb/live_modify_msb_test.go
git commit -m "test(sandbox): cover live env and mount modify flows"
```

### Task 7: Documentation, specs, and final gate

**Files:**
- Modify: `docs/configuration/launcher.md`
- Modify: `docs/configuration/mounts.md`
- Modify: `.operator-shared/specs/vm/reconfig-decision.md`
- Modify: `.operator-shared/specs/vm/live-mount-readback.md`
- Modify: `.operator-shared/specs/vm/lifecycle.md`
- Modify: `.operator-shared/specs/state/state-model.md`
- Modify: `.operator-shared/guides/msb-sdk-integration.md`
- Modify/create: `changelog.d/<PR-number>.changed.md` via `scripts/new-changelog-fragment.sh`

- [ ] **Step 1: Update the user docs**

In `docs/configuration/launcher.md` Resource Config Application table: change `env` to Live Modify + daemon restart (future commands; startup hooks/dockerd/long-running processes keep old env until next boot; existing values change without VM recreate); change `mounts` to Modify stop/start (preserves root disk, reruns startup hooks/docker/daemon, managed mounts unchanged, mixed/creation-time changes still recreate). Update the change-visibility prose to describe "restarting the project VM" for mounts and the server-restart/keep behavior for env, including that the warning never shows env/secret values. In `docs/configuration/mounts.md`, replace "A mount configuration change recreates the project VM" with the stop/start and root-disk-preservation contract and note mixed changes recreate.

- [ ] **Step 2: Fold the durable contract into the specs and guide**

In `.operator-shared/specs/vm/reconfig-decision.md`, add the live env/mount decision tiers, env effective-merge/readback, mount stop/start boot rule, strict mount readback rejection, pending daemon-restart/boot-setup markers honored on later launches, fingerprint ordering/fallback with the fresh attached-client re-check inside the exclusive recreate lock immediately before destroy, and prompt rules; update frontmatter `read_if` anchors. In `.operator-shared/specs/vm/live-mount-readback.md`, add `ConfigEnv`/`ParseConfigEnv` to the persisted-envelope readback contract and its live env patch use, and document `ConfigMountsStrict`/`ParseConfigMountsStrict` as the live-modify readback that errors on unknown variants while `ConfigMounts` keeps its lenient skip for degrade-tolerant consumers. In `.operator-shared/specs/state/state-model.md`, document `HomeState.PendingDaemonRestart` and `HomeState.PendingBootSetup` as retained-core per-project lifecycle markers with their write/clear contract. In `.operator-shared/specs/vm/lifecycle.md`, note that `vm.SetUpSandbox` in `setup-sandbox` clears the pending markers only after a successful daemon restart or boot-scoped setup and that a pending boot-setup marker makes a connected launch run the boot-scoped setup. In `.operator-shared/guides/msb-sdk-integration.md`, update the capability map/status so live env and mount modification are recorded as adopted (including the workdir/ports/secrets non-adoption or follow-ups as appropriate).

- [ ] **Step 3: Add the changelog fragment**

After the implementation PR exists, run:

```bash
scripts/new-changelog-fragment.sh changed 'Apply environment-only and extra-mount-only changes without recreating the project VM' <PR-number>
```

- [ ] **Step 4: Run documentation checks and the final gate**

Run: `make check-docs`
Expected: PASS (`brain-check`, `docs-linkcheck`; catalog stays under the 22,000-byte budget).

Run: `make check`
Expected: PASS. If formatting reports files, run `make fmt` and re-run `make check`.

- [ ] **Step 5: Commit**

```bash
git add docs/configuration/launcher.md docs/configuration/mounts.md .operator-shared/specs/vm/reconfig-decision.md .operator-shared/specs/vm/live-mount-readback.md .operator-shared/specs/vm/lifecycle.md .operator-shared/specs/state/state-model.md .operator-shared/guides/msb-sdk-integration.md changelog.d
git commit -m "docs(vm): document live env and mount modification"
```

---

## Verification Matrix

| Acceptance | Owning task |
|---|---|
| Env-only live modify uses `NoRestart`, no recreate, restarts daemon when running | 1, 2, 3, 6 |
| Extra-mount-only uses `Restart` stop/start, no destroy, boots as `VMBootStarted` | 1, 2, 5, 6 |
| Mixed env+mount and recreate-tier changes still recreate | 2, 4, 6 |
| Fingerprints and pending markers move only after success/verification and clear only after success | 2, 3, 4, 5, 6 |
| Pending daemon restart/boot setup retried on next launch; strict mount readback rejects unknown variants | 1, 4, 5, 6 |
| Attached-client prompts/warnings stay action-correct; fallback re-checks clients under the lock | 2, 3, 6 |
| Real-runtime env and mount modify work | 1, 6 |
| User docs/specs/changelog reflect the contract | 7 |
