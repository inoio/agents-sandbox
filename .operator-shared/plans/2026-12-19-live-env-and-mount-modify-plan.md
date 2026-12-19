# Live Env and Mount Modification Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Apply env-only changes live and extra-host-mount-only changes through a stop/start Modify of the existing project VM instead of recreating it, with recreate fallback and correct fingerprints.

**Architecture:** Extend the `msb` seam with the 0.8.7 env/mount modify fields and a `ConfigEnv` readback. `reconfig` adds live env/mount intents and action-specific prompts; `prepare` passes the intent and selected fingerprint writers into `vm`. `vm` applies a live modify under the exclusive project lock, verifies the persisted result, writes only the applied fingerprint, and falls back to the existing recreate path (or defers for an attached env restart) on failure. Mount modification uses `ModificationPolicyRestart`; env uses `ModificationPolicyNoRestart` plus the existing daemon-restart path.

**Tech Stack:** Go 1.27, microsandbox Go SDK 0.8.7, existing `msb` adapter/mocks, `reconfig`/`prepare`/`vm` packages, real-runtime `msb` tests.

**Spec:** `.operator-shared/plans/2026-12-19-live-env-and-mount-modify.md`

## Global Constraints

- Env-only live path: `Modify` with `ModificationPolicyNoRestart`; daemon restart when the VM stays running; no destroy/create.
- Mount-only live path: `Modify` with `ModificationPolicyRestart`; stop/start same VM; report `VMBootStarted` so startup hooks, dockerd, and the daemon run.
- Mixed env+mount and every existing recreate trigger keep the recreate path; env/secret/agent-config fold as today, mount diff is shown.
- Managed mounts `/home/dev`, `/workspace`, `/tmp` are never touched; only extra configured bind mounts are patched.
- Desired effective env is image `ENV` over host env; never remove an image-defined key or secret placeholder.
- Persist only the applied fingerprint (`EnvState` or `MountState`) after a successful modify/verification; persist nothing on failure; recreate persists all on `VMBootCreated`.
- Live modify runs under the exclusive per-`(slug, agent)` `ensure-vm.lock`; re-resolve and verify the same VM identity.
- Failed live modify falls back to recreate when no other client is attached; an attached env restart failure warns, clears the restart action, writes no fingerprint, and defers.
- Workdir has no launcher setting and stays `notModeled` with the fixed-`/workspace` reason. Do not implement live ports or secrets here.
- Use `make fmt`, `make lint`, and `-tags microsandbox_ffi_path` for package tests; final gate is `make check`.

## Review Focus

- **Image and secret env preservation:** a host env key removed while the image's Dockerfile `ENV` still defines it must remain in the VM environment; a secret placeholder must not disappear from future execs. Task 3 unit tests pin the patch and Task 6 real-runtime tests pin reality.
- **Attached env fallback:** an env modify failure after the user chose "Restart server" must not recreate/destroy the VM, restart the daemon, or write an `EnvState` fingerprint; it warns and defers. Task 3/4/6 pin this.
- **Mount boot handling and empty delta:** a mirrored mount change must preserve the root disk and return `VMBootStarted`; an already-matching live mount with a stale fingerprint must skip `Modify`/stop-start but still write `MountState`. Task 5 pins both.
- **Fingerprint ordering on failure:** readback failure, modify error, plan conflict, or post-modify verification mismatch must leave `state.yaml` untouched; fallback recreate writes all desired fingerprints only on creation; a callback write error warns and leaves the old fingerprint for idempotent retry. Task 3/4/5/6 pin this.
- **Prompt and change visibility:** with attached clients, mounts use the keep/quit restart-VM prompt (no apply option), env daemon restarts use keep/quit/restart-server and keep skips the modify; alone warnings carry the action-specific wording and change list. Task 2 tests pin these.

---

### Task 1: SDK modify env/mount projection and `ConfigEnv` readback

**Files:**
- Modify: `internal/sandbox/msb/config_values.go`
- Modify: `internal/sandbox/msb/translate.go`
- Modify: `internal/sandbox/msb/translate_test.go`
- Modify: `internal/sandbox/msb/sandbox.go`
- Create: `internal/sandbox/msb/configenv.go`
- Create: `internal/sandbox/msb/configenv_test.go`
- Create: `internal/sandbox/msb/configenv_msb_test.go`
- Modify: `internal/sandbox/msb/msbtest/testmock.go`

**Interfaces:**
- Produces: `msb.ModifyOptions` fields `Env map[string]string`, `EnvRemove []string`, `Mounts map[string]MountConfig`, `MountsRemove []string`.
- Produces: `msb.SandboxConfigReader.ConfigEnv() (map[string]string, error)` and `msb.ParseConfigEnv(configJSON string) (map[string]string, error)`.
- Produces on `msbtest.MockSandboxHandle`: `Env map[string]string`, `EnvErr error`, and `ConfigEnv()`.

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

- [ ] **Step 2: Run tests to confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/msb`
Expected: FAIL — `ModifyOptions` lacks fields, `ConfigEnv`/`ParseConfigEnv` undefined, drift test reports `Env`/`EnvRemove`/`Mounts`/`MountsRemove` unclassified/projected mismatch.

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

- [ ] **Step 4: Run tests to confirm pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/msb`
Expected: PASS (the `msb`-tagged round-trip test compiles; run it in Task 6 with KVM/runtime).

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/msb/config_values.go internal/sandbox/msb/translate.go internal/sandbox/msb/translate_test.go internal/sandbox/msb/sandbox.go internal/sandbox/msb/configenv.go internal/sandbox/msb/configenv_test.go internal/sandbox/msb/configenv_msb_test.go internal/sandbox/msb/msbtest/testmock.go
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
// mounts only + AgentConfig (daemon) -> folded: no RestartDaemons, no agent-config Change.
// env + mounts + AgentConfig (daemon) -> Recreate true, ModifyEnv/ModifyMounts false,
//   Changes contains bind-mounts (env/agent config folded).
// secret changed -> Recreate true; env+secret remains folded (no env change row).
// image recreate + mounts -> Recreate true and bind-mounts row present.
// mounts + daemonless agent config -> Recreate false, ModifyMounts true, no NewSessionAgentConfig.
```

Add `TestResolveReconfigLiveActions` cases:
- `Plan{ModifyMounts:true, Changes:...}` alone -> `ApplyActions{ModifyMounts:true, FallbackRecreate:true}`, warning contains `"restarting the project VM"`.
- same with one other client, select keep -> empty actions; quit -> error; prompt message contains `"restarting the VM"` and change label.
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
if !d.Recreate && !d.ModifyMounts && len(flags.AgentConfig) > 0 {
    if flags.DaemonlessAgent {
        d.NewSessionAgentConfig = flags.AgentConfig
    } else {
        d.RestartDaemons = true
        d.Changes = append(d.Changes, Change{Label: changeLabelAgentConfig, Details: flags.AgentConfig})
    }
}
```

In `prompts.go`, share the VM prompt body between `PromptA` (verb "rebuilding the VM") and `PromptRestartVM` (verb "restarting the VM"). In `ResolveReconfig`, resolve in order: `Recreate` (unchanged); `ModifyMounts` (alone warn `"restarting the project VM"` + `ApplyActions{ModifyMounts:true, FallbackRecreate:true}`; attached use `PromptRestartVM`, keep/quit only, no apply action); then `RestartDaemons || ModifyEnv` (alone warn action `"restarting the agent daemon"` or `"updating environment variables for new commands"` for daemonless env, return `ModifyEnv/ Restart` with `FallbackRecreate: plan.ModifyEnv`; attached daemonless env logs one info line and applies with no prompt; attached daemon uses `PromptB`, restart returns `ModifyEnv`/`Restart` with `FallbackRecreate:false`, keep skips the modify); then `NewSessionAgentConfig` info line unchanged.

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
- Produces on `vm.ProjectVMCreation`: `LiveModify LiveModifyKind`, `FallbackRecreate bool`, `WriteLiveFingerprint func(LiveModifyKind) error`, `OnLiveModifyDeferred func()`.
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

- running VM + env change: pre fresh status running, `ConfigEnv` old, `Modify` records options; post fresh `ConfigEnv` desired, `ConnectSb` connected; assert no `Destroy`/`CreateSandbox`; pre `ModifiedOptions` has `PolicyNoRestart`, `Env` desired changes, `EnvRemove`; boot `VMBootConnected`; `WriteLiveFingerprint` called with `LiveModifyEnv`.
- stopped VM: pre status stopped; modify + post fresh `StartSb`; boot `VMBootStarted`; no destroy/create.
- modify error with `FallbackRecreate:true`: warns `recreating the project VM`, `Destroy` called and `CreateSandbox` called, boot `VMBootCreated`, `WriteLiveFingerprint` not called by the failed live path.
- modify error with `FallbackRecreate:false`: `OnLiveModifyDeferred` called, no destroy/create, post/connect existing VM returned, boot `VMBootConnected`, warning contains `deferring`.
- plan conflicts with nil error: treated as failure (fallback/defer path above).
- live env already equals desired (stale fingerprint): no `Modify` call, fingerprint callback called, VM connected.
- `ConfigEnv` read error: live failure with fallback/defer, no Modify call.
- fingerprint callback error: warns and still returns success (no fallback).

- [ ] **Step 2: Run tests to confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm`
Expected: FAIL — `LiveModifyKind`/fields/functions undefined.

- [ ] **Step 3: Implement framework and env apply**

Add the `ProjectVMCreation` fields and in `EnsureProjectVM`, before the shared-lock fast path:

```go
if found && !creation.Options.Recreate && creation.LiveModify != LiveModifyNone {
    outcome, sb, boot, err := applyLiveModify(ctx, creation, name)
    if err != nil { return nil, VMBootConnected, err }
    switch outcome {
    case liveModifyApplied, liveModifyDeferred:
        return sb, boot, nil
    case liveModifyFallback:
        creation.Options.Recreate = true
    }
}
```

In `live_modify.go`, define the outcome enum and implement `applyLiveModify`: take `projectVMLock(creation.Seams)(creation.Key)` exclusively; resolve a fresh handle by name and require `sameVMHandle(creation.Existing, fresh)`; dispatch `LiveModifyEnv`; on any failure use a shared `liveFailure` helper: if `FallbackRecreate` warn `live %s update failed: %v; recreating the project VM` and return `liveModifyFallback`; otherwise warn `live %s update failed: %v; keeping the current VM and deferring the change`, call `OnLiveModifyDeferred`, connect/start `creation.Existing` via `resolveExistingVM` under the lock, and return `liveModifyDeferred`.

Env path: read `fresh.ConfigEnv()`; compute `desired := buildProjectVMEnv(creation.Env.Vars, creation.Image.Env)`; `opts, changed := buildEnvModifyOptions(liveEnv, desired)`; when changed call `fresh.Modify(ctx, opts)` and treat error or `plan != nil && len(plan.Conflicts)>0` as failure; re-resolve a fresh handle with `sameVMHandle`, re-read `ConfigEnv`, and require `maps.Equal(got, desired)` or fail; invoke `WriteLiveFingerprint(LiveModifyEnv)` if non-nil and warn `persisting live %s fingerprint: %v (continuing)` using `LiveModifyEnv.label()` on error; call `resolveExistingVM(ctx, verified, creation.Options, name, creation.UI, nil)` and return `liveModifyApplied` with its `sb, boot`.

`buildEnvModifyOptions` sets `Policy: ModificationPolicyNoRestart`, adds only differing/absent desired keys to `Env`, and sorts live keys absent from desired into `EnvRemove`; with no diff return zero-ish options and `changed=false`.

- [ ] **Step 4: Run tests to confirm pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/vm/vm_lifecycle.go internal/sandbox/vm/live_modify.go internal/sandbox/vm/live_modify_test.go internal/sandbox/vm/live_modify_flow_test.go
git commit -m "feat(vm): apply live env changes without recreating the project VM"
```

### Task 4: Prepare decision plumbing and live fingerprint writers

**Files:**
- Modify: `internal/sandbox/prepare/reconfig.go`
- Modify: `internal/sandbox/prepare/prepare.go`
- Modify: `internal/sandbox/prepare/run_envstate.go`
- Modify: `internal/sandbox/prepare/reconfig_test.go`
- Modify: `internal/sandbox/prepare/prepare_test.go`
- Modify: `internal/sandbox/prepare/run_envstate_test.go`

**Interfaces:**
- Produces on `prepare.reconfigDecision`: `ModifyEnv bool`, `ModifyMounts bool`, `FallbackRecreate bool`.
- Produces: `persistEnvState(k state.Key, env state.EnvState) error`, `persistMountState(k state.Key, mount state.MountState) error`.
- Consumes: `reconfig.ApplyActions` from Task 2 and the `vm.ProjectVMCreation` live fields from Task 3 (`LiveModify`, `FallbackRecreate`, `WriteLiveFingerprint`, `OnLiveModifyDeferred`).

- [ ] **Step 1: Write the failing tests**

In `run_envstate_test.go`, add tests: existing state with all fingerprints -> `persistEnvState` changes only `EnvState` and preserves secret/network/mount/home/image; `persistMountState` changes only `MountState`; missing state is a no-op; corrupt state returns an error. In `reconfig_test.go`, add a test through `resolveReconfigDecision` asserting `ModifyEnv`/`ModifyMounts`/`FallbackRecreate` carry the actions' values (use the existing reconfiguration test harness/mocks; set env/mount changes and assert the returned decision). In `prepare_test.go`, update the three direct `ensureVMStage` calls for the pointer `plan` parameter.

- [ ] **Step 2: Run tests to confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare`
Expected: FAIL — fields/helpers undefined.

- [ ] **Step 3: Implement plumbing and writers**

Add the three fields to `reconfigDecision` and populate them from `ResolveReconfig` actions in `resolveReconfigDecision`. In `run_envstate.go`:

```go
func persistEnvState(k state.Key, env state.EnvState) error {
    return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
        if !exists { return false, nil }
        cur.EnvState = env
        return true, nil
    })
}
func persistMountState(k state.Key, mount state.MountState) error {
    return state.WithHomeState(k, func(cur *state.HomeState, exists bool) (bool, error) {
        if !exists { return false, nil }
        cur.MountState = mount
        return true, nil
    })
}
```

Change `ensureVMStage` to take `plan *reconfigPlan` (update the `PrepareSandbox` call to `&plan`). Pass to `vm.ProjectVMCreation`: `LiveModify` mapped from `plan.decision.ModifyEnv`/`ModifyMounts` to `vm.LiveModifyEnv`/`vm.LiveModifyMounts` (`vm.LiveModifyNone` otherwise); `FallbackRecreate: plan.decision.FallbackRecreate`; `WriteLiveFingerprint` selecting `persistEnvState(session.key, home.fingerprints.Env)` or `persistMountState(session.key, home.fingerprints.Mount)` by kind; `OnLiveModifyDeferred: func() { plan.decision.Restart = false }`.

- [ ] **Step 4: Run tests to confirm pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/prepare/reconfig.go internal/sandbox/prepare/prepare.go internal/sandbox/prepare/run_envstate.go internal/sandbox/prepare/reconfig_test.go internal/sandbox/prepare/prepare_test.go internal/sandbox/prepare/run_envstate_test.go
git commit -m "feat(prepare): carry live modify intents and selected fingerprint writes"
```

### Task 5: VM mount live-modify path

**Files:**
- Modify: `internal/sandbox/vm/live_modify.go`
- Modify: `internal/sandbox/vm/live_modify_test.go`
- Modify: `internal/sandbox/vm/live_modify_flow_test.go`

**Interfaces:**
- Consumes: live-modify framework, outcome/failure helper, `freshProjectVMHandle`, `sameVMHandle`, `WriteLiveFingerprint` from Task 3.
- Produces helpers: `buildMountModifyOptions(live map[string]msb.MountConfig, desired mounts.Mounts) (msb.ModifyOptions, bool, error)`, `isManagedMountTarget(target string) bool`, `bindMountMatches(live, desired msb.MountConfig) bool`.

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

- running VM mount change: pre fresh status running with live mounts old + managed; Modify succeeds; post fresh mounts desired; assert no destroy/create; pre `ModifiedOptions` has `PolicyRestart`, expected `Mounts`/`MountsRemove`; boot `VMBootStarted` even if post `ConnectOrStart` returns connected; `WriteLiveFingerprint(LiveModifyMounts)` called once.
- stopped VM mount change: pre status stopped; modify succeeds; post fresh `StartSb` -> boot `VMBootStarted`; no destroy/create.
- empty delta running: no `Modify`, boot `VMBootConnected`, `MountState` callback called.
- `ConfigMounts` error or non-bind extra: no Modify, fallback/defer per config (mount alone uses fallback path).
- post-modify mount verification mismatch: treated as failure and falls back (no fingerprint callback).

- [ ] **Step 2: Run tests to confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm`
Expected: FAIL — mount helper/case missing.

- [ ] **Step 3: Implement mount path**

`buildMountModifyOptions` builds `msb.Mount.Bind(m.Source, msb.MountOptions{Readonly: m.Readonly})` for each desired mount, ignores managed targets in live (`/home/dev`, `/workspace`, `/tmp`), errors if a non-managed live mount is not `msb.MountKindBind`, compares bind source/access/flags to decide replacement (`Mounts`), and sorts removed live non-managed targets into `MountsRemove`; set `Policy: msb.ModificationPolicyRestart`.

Add the `LiveModifyMounts` case to `applyLiveModify`: read `fresh.ConfigMounts()`, build options; capture `originalStatus := fresh.Status()`; if `changed`, call `fresh.Modify`, treat error/conflicts as failure, re-resolve a fresh handle and re-read mounts, require `buildMountModifyOptions(postMounts, desired)` to return `changed == false` and no error; invoke `WriteLiveFingerprint(LiveModifyMounts)` with the same warning-on-error rule (`LiveModifyMounts.label()` is `"mount"`); connect/start the verified handle via `resolveExistingVM`; if `changed && originalStatus == msb.SandboxStatusRunning && boot == VMBootConnected`, force `boot = VMBootStarted` (the Modify stop/start booted the VM); return `liveModifyApplied`. With `changed == false`, skip `Modify` and the post readback, write the fingerprint, and return the normal connect/start boot.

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

- env-only change against a running VM: `Modify` receives `PolicyNoRestart` with expected env diff; no `Destroy`/`CreateSandbox`; daemon restart path is exercised (force-restart daemon mock); only `EnvState` in `state.yaml` changes, other fingerprints/home fields preserved.
- mount-only change against a running VM: `Modify` receives `PolicyRestart` with expected mount patch; no destroy/create; boot setup runs (mock startup hook/daemon setup); only `MountState` changes.
- mixed env+mount: still destroys/creates and persists all fingerprints on `VMBootCreated`.
- modify failure alone: falls back to recreate and persists all desired fingerprints after creation; modify failure with `FallbackRecreate:false` (attached env case): `state.yaml` unchanged, no destroy/create, and `plan.decision.Restart` cleared so setup does not restart the daemon.
- stale fingerprint with already-matching live env/mount: no recreate and no stop/start; fingerprint is repaired.

In `live_modify_msb_test.go` (`//go:build msb`), use `msbtest/runtime.EnsureIsolatedRuntime(t)` and the real SDK/adapter:

- `TestLiveEnvModifyUpdatesFutureExec`: create a detached sandbox with env `LIVE_ENV=old`; use `handle.Modify(ModifyOptions{Env: map[string]string{"LIVE_ENV":"new"}, Policy: ModificationPolicyNoRestart})`; assert a new `Shell` command prints `new` (the `Shell` API merges the sandbox env; use `printf '%s' "$LIVE_ENV"`).
- `TestRestartMountModifyPreservesSandboxAndRootDisk`: create sandbox with a host temp dir mounted at `/data`; write a sentinel file under `/persist` via the SDK FS/Exec as root; `Modify` with `Mounts["/data"]` (or replace) and `MountsRemove` using `ModificationPolicyRestart`; assert the same sandbox ID remains, the new mount content is visible, a removed mount path is gone, and the root-disk sentinel still exists after the stop/start.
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
- Modify: `.operator-shared/guides/msb-sdk-integration.md`
- Modify/create: `changelog.d/<PR-number>.changed.md` via `scripts/new-changelog-fragment.sh`

- [ ] **Step 1: Update the user docs**

In `docs/configuration/launcher.md` Resource Config Application table: change `env` to Live Modify + daemon restart (future commands; startup hooks/dockerd/long-running processes keep old env until next boot; existing values change without VM recreate); change `mounts` to Modify stop/start (preserves root disk, reruns startup hooks/docker/daemon, managed mounts unchanged, mixed/creation-time changes still recreate). Update the change-visibility prose to describe "restarting the project VM" for mounts and the server-restart/keep behavior for env, including that the warning never shows env/secret values. In `docs/configuration/mounts.md`, replace "A mount configuration change recreates the project VM" with the stop/start and root-disk-preservation contract and note mixed changes recreate.

- [ ] **Step 2: Fold the durable contract into the specs and guide**

In `.operator-shared/specs/vm/reconfig-decision.md`, add the live env/mount decision tiers, env effective-merge/readback, mount stop/start boot rule, fingerprint ordering/fallback, and prompt rules; update frontmatter `read_if` anchors. In `.operator-shared/specs/vm/live-mount-readback.md`, add `ConfigEnv`/`ParseConfigEnv` to the persisted-envelope readback contract and the live env patch use. In `.operator-shared/guides/msb-sdk-integration.md`, update the capability map/status so live env and mount modification are recorded as adopted (including the workdir/ports/secrets non-adoption or follow-ups as appropriate).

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
git add docs/configuration/launcher.md docs/configuration/mounts.md .operator-shared/specs/vm/reconfig-decision.md .operator-shared/specs/vm/live-mount-readback.md .operator-shared/guides/msb-sdk-integration.md changelog.d
git commit -m "docs(vm): document live env and mount modification"
```

---

## Verification Matrix

| Acceptance | Owning task |
|---|---|
| Env-only live modify uses `NoRestart`, no recreate, restarts daemon when running | 1, 2, 3, 6 |
| Extra-mount-only uses `Restart` stop/start, no destroy, boots as `VMBootStarted` | 1, 2, 5, 6 |
| Mixed env+mount and recreate-tier changes still recreate | 2, 4, 6 |
| Fingerprints move only after success/verification; failure falls back/defer safely | 2, 3, 4, 5, 6 |
| Attached-client prompts/warnings stay action-correct | 2, 6 |
| Real-runtime env and mount modify work | 1, 6 |
| User docs/specs/changelog reflect the contract | 7 |
