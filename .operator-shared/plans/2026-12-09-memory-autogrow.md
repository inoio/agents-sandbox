# Mid-session Memory Auto-grow Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add the opt-in supervisor that grows a project VM's live memory target before the guest hits its limit, plus the post-session enable and make-permanent offers.

**Architecture:** The pressure watcher stays a sampler and gains a per-sample callback. A new `autogrow` unit owns the threshold, 5 % step, ceiling, host guard, and one-in-flight resize loop. A narrow `msb.SandboxResizer` role and a shared `resize.ApplyLiveChange` (extracted from `vm.reconcileResourceConfig`) perform the modify → wait → confirm. The session starts the supervisor beside the watcher in both the attach and serve-only paths; the existing repair offers gain the enable question, and a new make-permanent offer persists a successful grow.

**Tech Stack:** Go 1.27, microsandbox Go SDK v0.8, cobra/viper, testify.

**Spec:** `.operator-shared/specs/resources/memory-autogrow.md`

## Global Constraints

- Go 1.27; run `make fmt` and `make lint` (never `go vet`); `make test` at the end.
- The supervisor is opt-in and off by default (`memory-autogrow.enabled` default false).
- Every config write goes through the owner-layer selection, env/flag shadowing, project-trust approval, and the atomic writer (`resourceproposal.PersistSetting`).
- Never write to the terminal while the attach owns it; the supervisor is silent and reports after the session.
- At most one grow in flight; only `applied` counts as grown.
- Unknown figures (zero limit, unknown host availability) are never read as zero-cost/free.
- Targets Linux (KVM) and macOS (Apple Silicon); `hostfigures.AvailableMemoryMiB` is unknown on macOS.

## Review Focus

1. A metrics sample with `MemoryLimitBytes == 0` must never trip or grow (Tasks 1, 6).
2. A refused, failed, or timed-out step must never be reported grown or offered permanent (Tasks 3, 6, 11).
3. Teardown during convergence must be bounded and record the step as unconfirmed (Task 6).
4. An OOM at an explicit ceiling must write `memory-autogrow.max`, not the ineffective `memory` (Task 12).
5. A non-interactive run must never block on a prompt or write config (Tasks 11, 12).

## File Structure

- `internal/sandbox/pressure/pressure.go` — add the conjunctive growth predicate.
- `internal/sandbox/msb/sandbox.go` — `SandboxResizer` role; `realSandbox` implements it.
- `internal/sandbox/resize/resize.go` — shared modify → wait → confirm applier.
- `internal/viperconfig/config.go`, `setting_writer.go` — `memory-autogrow` keys and `SettingValue`.
- `internal/runoptions/runoptions.go`, `internal/sandbox/options/options.go` — carry the resolved keys.
- `internal/sandbox/autogrow/` — ceiling resolution, step math, supervisor.
- `internal/sandbox/prepare/prepare.go` — expose `Resizer()` and `BootMaxMemoryMiB()`.
- `internal/sandbox/session/pressure_watch.go` — per-sample callback.
- `internal/sandbox/session/run.go`, `run_pressure.go` — supervisor wiring and post-session offers.
- `internal/sandbox/resourceproposal/` — enable, make-permanent, and explicit-ceiling offers.
- `docs/configuration/launcher.md`, `docs/troubleshooting.md`, `changelog.d/` — user-facing docs.

---

### Task 1: Conjunctive memory-pressure predicate

**Files:**
- Modify: `internal/sandbox/pressure/pressure.go`
- Test: `internal/sandbox/pressure/pressure_test.go`

**Interfaces:**
- Produces: `func UnderPressureAll(usedMiB, limitMiB uint32, t Threshold) bool` — true only when `used ≥ Percent` **and** `free ≤ FloorMiB`; false for a zero limit.

- [x] **Step 1: Write the failing test**

Add `TestUnderPressureAll` with the growth threshold `Threshold{Percent: 0.80, FloorMiB: 1024}` and these rows:

```go
{name: "unknown limit", used: 0, limit: 0, want: false}
{name: "small limit trips at 80 percent", used: 1639, limit: 2048, want: true}
{name: "small limit just below 80 percent", used: 1638, limit: 2048, want: false}
{name: "small limit below 80 percent despite low free", used: 1024, limit: 2048, want: false}
{name: "large limit trips at one GiB free", used: 31744, limit: 32768, want: true}
{name: "large limit above one GiB free", used: 30720, limit: 32768, want: false}
{name: "at the limit", used: 2048, limit: 2048, want: true}
```

- [x] **Step 2: Run test to verify it fails**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/pressure -run TestUnderPressureAll -v`
Expected: FAIL with `undefined: UnderPressureAll`.

- [x] **Step 3: Implement the predicate**

Add `UnderPressureAll` beside `UnderPressure`, reusing the same integer-safe percent comparison and the `usedMiB <= limitMiB` guard, and replacing the final `||` with `&&`. Do not change `UnderPressure`.

- [x] **Step 4: Run test to verify it passes**

Run the same command. Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/sandbox/pressure/pressure.go internal/sandbox/pressure/pressure_test.go
git commit -m "feat(pressure): add conjunctive growth predicate"
```

---

### Task 2: `SandboxResizer` role on the live sandbox

**Files:**
- Modify: `internal/sandbox/msb/sandbox.go`
- Test: `internal/sandbox/msb/msb_test.go`

**Interfaces:**
- Produces: `type SandboxResizer interface { ModifyWithResizeTracking(...); WaitForResizeOperations(...) }` with the same signatures as `SandboxResourceControl`.
- Produces: `realSandbox` implements `SandboxResizer`.

- [x] **Step 1: Write the failing test**

Add `TestRealSandboxResizeSurfaceDelegates`: swap `realSandboxHandleModifyWithResizeTracking` and `realSandboxHandleWaitForResizeOperations` with the same fakes the handle tests use, call both methods on `realSandbox{}`, and assert the translated `SandboxModificationResult` and `[]ResizeStatus`. Add the compile-time assertion `var _ SandboxResizer = realSandbox{}`.

- [x] **Step 2: Run test to verify it fails**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/msb -run TestRealSandboxResizeSurfaceDelegates -v`
Expected: FAIL (methods undefined / assertion fails).

- [x] **Step 3: Implement the role and delegation**

Declare the interface next to `SandboxResourceControl`. Implement both methods on `realSandbox` by delegating to `realSandboxHandle{handle: s.sandbox}`, so the existing error translation is reused.

- [x] **Step 4: Run test to verify it passes**

Run the same command. Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/sandbox/msb/sandbox.go internal/sandbox/msb/msb_test.go
git commit -m "feat(msb): add SandboxResizer role on the live sandbox"
```

---

### Task 3: Shared live-resize applier

**Files:**
- Create: `internal/sandbox/resize/resize.go`
- Test: `internal/sandbox/resize/resize_test.go`
- Modify: `internal/sandbox/vm/vm_resources.go`
- Modify: `internal/sandbox/vm/vm_resources_test.go`

**Interfaces:**
- Produces: `func ApplyLiveChange(ctx context.Context, r msb.SandboxResizer, mo msb.ModifyOptions, timeout time.Duration) (bool, error)` — sets `mo.Policy = ModifyOptions`'s `NoRestart`, applies, rejects plan conflicts, waits up to `timeout`, and returns `applied=false` with an error for any non-applied resource. `applied` is true only when the runtime accepted at least one operation and every accepted operation converged; a nil result or a plan with no operations reports `applied=false, err=nil`.
- Consumes: `msb.SandboxResizer` (Task 2).

- [x] **Step 1: Write the failing test**

Add `TestApplyLiveChangeRefusedSurfaces`: a fake resizer returns one memory operation and a wait status `ResizeConvergenceGuestRefused`; assert the error names `memory is guest-refused`. Add `TestApplyLiveChangeModifyError` (modify error is returned) and `TestApplyLiveChangeNoOperations` (nil result → nil).

- [x] **Step 2: Run test to verify it fails**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/resize -run TestApplyLiveChange -v`
Expected: FAIL with `no Go files` / undefined.

- [x] **Step 3: Move the applier**

Move the bodies of `vm.applyLiveResourceChange`, `vm.unconfirmedResizes`, and `vm.summarizeConflicts` into `resize` (keep the helper names unexported there). `ApplyLiveChange` takes the timeout parameter, so `vm` keeps `resizeConvergeTimeout` and its test seam. In `vm.reconcileResourceConfig`, replace the call with `resize.ApplyLiveChange(ctx, handle, mo, resizeConvergeTimeout)`. Move `TestSummarizeConflicts` to `resize_test.go`.

- [x] **Step 4: Run tests to verify they pass**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/vm ./internal/sandbox/resize -run 'TestApplyLiveChange|TestReconcileResourceConfig|TestSummarizeConflicts' -v`
Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/sandbox/resize internal/sandbox/vm/vm_resources.go internal/sandbox/vm/vm_resources_test.go
git commit -m "refactor(resize): share the live-resize applier"
```

---

### Task 4: `memory-autogrow` config keys

**Files:**
- Modify: `internal/viperconfig/config.go`
- Test: `internal/viperconfig/config_test.go`
- Modify: `internal/sandbox/options/options.go`
- Modify: `internal/runoptions/runoptions.go`
- Test: `internal/runoptions/runoptions_test.go`

**Interfaces:**
- Produces: `type MemoryAutogrowConfig struct { Enabled bool; Max string }` with `mapstructure:"enabled"` / `"max"`, nested under `Config.MemoryAutogrow` with `mapstructure:"memory-autogrow"`.
- Produces: `options.RunOptions.MemoryAutogrowEnabled bool` and `options.RunOptions.MemoryAutogrowMax string`.

- [x] **Step 1: Write the failing test**

In `viperconfig`, extend the existing config-file and env resolution tests: a file with `memory-autogrow:\n  enabled: true\n  max: 6G` resolves `true`/`"6G"`, and `AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED=true` / `AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX=6G` resolve the same. In `runoptions`, assert `Build` copies both into `RunOptions`.

- [x] **Step 2: Run tests to verify they fail**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/viperconfig ./internal/runoptions -run 'MemoryAutogrow' -v`
Expected: FAIL (unknown fields/keys).

- [x] **Step 3: Implement the keys and fields**

Add the nested config struct and the two `RunOptions` fields, then copy them in `runoptions.Build` under the `cfg != nil` branch. The derived key registry and env binding follow from the struct tags; no flag is added.

- [x] **Step 4: Run tests to verify they pass**

Run the same command. Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/viperconfig internal/sandbox/options/options.go internal/runoptions
git commit -m "feat(config): add memory-autogrow keys"
```

---

### Task 5: Ceiling resolution and step math

**Files:**
- Create: `internal/sandbox/autogrow/ceiling.go`
- Test: `internal/sandbox/autogrow/ceiling_test.go`

**Interfaces:**
- Produces: `type CeilingSource string` with `CeilingDerived` (`"derived"`), `CeilingExplicit` (`"explicit"`), `CeilingBootMax` (`"boot-max"`).
- Produces: `func ResolveCeiling(bootMaxMiB, appliedMiB, explicitMaxMiB uint32) (uint32, CeilingSource)`.
- Produces: `func StepMiB(currentMiB uint32) uint32` — `(currentMiB + 19) / 20`, at least 1.

`ResolveCeiling` rules: explicit non-zero wins; otherwise `roundUpGiB(appliedMiB + appliedMiB/2)`. Clamp to `bootMaxMiB` when it is non-zero. Report `CeilingBootMax` when the result equals a non-zero boot max, else the origin that produced it.

- [x] **Step 1: Write the failing test**

`TestResolveCeiling` rows: `(32768,4096,0)→(6144,derived)`, `(32768,4096,5120)→(5120,explicit)`, `(32768,4096,40960)→(32768,boot-max)`, `(32768,32768,0)→(32768,boot-max)`, `(0,4096,0)→(6144,derived)`, `(32768,3000,0)→(5120,derived)`, `(32768,4096,3072)→(3072,explicit)`. `TestStepMiB` rows: `4096→205`, `1→1`, `20→1`, `21→2`.

- [x] **Step 2: Run test to verify it fails**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/autogrow -run 'TestResolveCeiling|TestStepMiB' -v`
Expected: FAIL (undefined).

- [x] **Step 3: Implement the two functions**

Use a local `roundUpGiB` (the `resourceproposal` one is unexported). Keep the clamp overflow-safe by comparing before adding.

- [x] **Step 4: Run test to verify it passes**

Run the same command. Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/sandbox/autogrow
git commit -m "feat(autogrow): resolve the ceiling and step"
```

---

### Task 6: The auto-grow supervisor

**Files:**
- Create: `internal/sandbox/autogrow/autogrow.go`
- Test: `internal/sandbox/autogrow/autogrow_test.go`

**Interfaces:**
- Produces: `type Config struct { CeilingMiB uint32; CeilingSource CeilingSource; BootMaxMiB uint32 }`.
- Produces: `type Step struct { FromMiB, ToMiB uint32 }`.
- Produces: `type Outcome struct { GrownToMiB uint32; Steps []Step; AtCeiling bool; SkippedByHost bool; Unconfirmed bool; Err error }`.
- Produces: `func GrowthThreshold() pressure.Threshold` — `{Percent: 0.80, FloorMiB: 1024}`.
- Produces: `func Start(ctx context.Context, r msb.SandboxResizer, cfg Config, ui termio.Logger) *Supervisor`.
- Produces: `func (s *Supervisor) Observe(m *msb.Metrics)` (non-blocking, latest-wins) and `func (s *Supervisor) Stop() Outcome`.

Behavior: a zero `Config.CeilingMiB` or nil resizer means no-op. `Observe` stores the newest sample and wakes the loop. On each wake the loop re-evaluates from the newest sample's live limit as the basis (`liveMiB = MemoryLimitBytes`), never the pre-apply tracked value; a sample whose limit predates the confirmed basis was queued during a resize and is ignored until one reflects it, while consecutive such samples mean another client shrank the VM and the renewed basis is adopted. Grow when `pressure.UnderPressureAll(usedMiB, liveMiB, GrowthThreshold())`, the target `min(liveMiB+StepMiB(liveMiB), ceiling)` is above `liveMiB`, and the host guard passes. A target at or below the live limit means the ceiling holds it there, so the supervisor reports the ceiling and stops. Reread the live limit immediately before the modify (`Config.LiveLimitMiB`) and skip the step unless the target still exceeds it, because the runtime admits a live decrease when the guest can release the memory. Stop on the ceiling or on an `ApplyLiveChange` error, except when the newest sample already shows the live limit at or above the attempted target (another client's growth): adopt that limit as the basis and continue supervision without recording a step, since only a resize this supervisor confirmed applied counts as its growth. A host-budget skip (`available < delta + 1024 MiB`, only when the figure is known) is not a stop: record it, wait for the next sample, and re-evaluate. Teardown cancels and waits `stopTimeout` (2 s); an unfinished step sets `Unconfirmed`.

The host-availability read is injected through `Config.HostAvailableMiB` (nil means unknown), so a test pins the host without a package seam. Test seams: `var stopTimeout = 2*time.Second`, `var convergeTimeout = 10*time.Second`.

- [x] **Step 1: Write the failing tests**

Use a fake resizer that records `msb.ModifyOptions` and returns one memory operation, with a configurable `apply` hook. Write: `TestSupervisorGrowsOnTrip` (limit 4096, used 3300 → one call `MemoryMiB: 4301`, policy `NoRestart`, outcome `GrownToMiB: 4301`), `TestSupervisorStopsAtCeiling` (ceiling 4200 → target 4200, `AtCeiling`), `TestSupervisorSkipsUnknownLimit`, `TestSupervisorStopsOnNonApplied` (`apply` error → `Err` non-nil, one call), `TestSupervisorHostReserve` (seam returns `delta+reserve-1` → `SkippedByHost`, no call), `TestSupervisorDisabled` (zero config → no goroutine/call), and `TestSupervisorUnconfirmedAtStop` (apply ignores context; short `stopTimeout` → `Unconfirmed`).

- [x] **Step 2: Run tests to verify they fail**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/autogrow -run TestSupervisor -v`
Expected: FAIL (undefined).

- [x] **Step 3: Implement the supervisor**

One goroutine, a `wake chan struct{}` of capacity 1, a mutex-guarded latest sample and outcome. Call `resize.ApplyLiveChange(ctx, resizer, msb.ModifyOptions{MemoryMiB: target}, convergeTimeout)`. After an applied step, update `currentMiB` and re-evaluate the newest sample once. Report each step through `ui.Verbosef` only after `Stop` returns to the caller (the session logs the outcome), never from the sampling path.

- [x] **Step 4: Run tests to verify they pass**

Run the same command. Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/sandbox/autogrow
git commit -m "feat(autogrow): add the memory supervisor"
```

---

### Task 7: Expose the resizer and boot maximum on the prepared session

**Files:**
- Modify: `internal/sandbox/prepare/prepare.go`
- Test: `internal/sandbox/prepare/prepare_test.go`
- Modify: `internal/sandbox/session/run.go` (`preparedSandbox`)
- Modify: `internal/sandbox/session/helpers_test.go`

**Interfaces:**
- Produces: `func (s *Session) Resizer() msb.SandboxResizer` and `func (s *Session) BootMaxMemoryMiB() uint32`.
- Produces: `preparedSandbox` gains `Resizer() msb.SandboxResizer` and `BootMaxMemoryMiB() uint32`.

- [x] **Step 1: Write the failing test**

Add `TestNewSessionExposesResizerAndBootMax`: build a `*Session` via `newSession` with a fake `msb.Sandbox` that implements `SandboxResizer` and a plan whose boot max is 8192; assert `Resizer()` is non-nil and `BootMaxMemoryMiB() == 8192`. Add a second case with a plan boot max of 0 and assert the fallback `vm.BootMaxMemoryMiB()`.

- [x] **Step 2: Run test to verify it fails**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run TestNewSessionExposes -v`
Expected: FAIL (undefined methods).

- [x] **Step 3: Implement the surface**

Add `bootMaxMemoryMiB uint32` to `reconfigPlan`, set it in the plan stage from `bootMaxMemoryMiB(live)`, and in `newSession` fall back to `vm.BootMaxMemoryMiB()` when it is zero. Store `resizer, _ := sb.(msb.SandboxResizer)` and the boot max on `Session`. Add the two methods to `preparedSandbox` and to `fakePrepared` (returning the fake's fields).

- [x] **Step 4: Run tests to verify they pass**

Run the same command, then `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/session -run 'Test.*Compile|TestRun' -v`
Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/sandbox/prepare internal/sandbox/session/run.go internal/sandbox/session/helpers_test.go
git commit -m "feat(prepare): expose the resizer and boot maximum"
```

---

### Task 8: Per-sample callback on the pressure watcher

**Files:**
- Modify: `internal/sandbox/session/pressure_watch.go`
- Test: `internal/sandbox/session/pressure_watch_test.go`
- Modify: `internal/sandbox/session/run.go` (call site)

**Interfaces:**
- Produces: `func startPressureWatcher(ctx context.Context, sb msb.SandboxObserver, t pressure.Threshold, onSample func(*msb.Metrics)) func() pressureSummary`.

- [x] **Step 1: Write the failing test**

Add `TestPressureWatcherDeliversEverySample`: a fake stream yields a valid sample and a sample with `MemoryLimitBytes == 0`, then ends; the callback records both. Assert the callback is called for every sample (including the unknown-limit one) and that a nil callback is accepted.

- [x] **Step 2: Run test to verify it fails**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/session -run TestPressureWatcherDeliversEverySample -v`
Expected: FAIL (too many arguments / undefined).

- [x] **Step 3: Implement the callback**

Add `onSample` to the watcher struct; call it from `sample` and `stream` after `fold`, outside the watcher mutex. Never block on it (the supervisor's `Observe` is non-blocking). Update every existing call site (production and tests) to pass `nil`.

- [x] **Step 4: Run tests to verify they pass**

Run the same command and then `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/session -run TestPressureWatcher -v`
Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/sandbox/session/pressure_watch.go internal/sandbox/session/pressure_watch_test.go internal/sandbox/session/run.go
git commit -m "feat(session): deliver pressure samples to a callback"
```

---

### Task 9: Start and stop the supervisor in the attach path

**Files:**
- Modify: `internal/sandbox/session/run.go`
- Modify: `internal/sandbox/session/run_pressure.go`
- Test: `internal/sandbox/session/run_pressure_test.go`
- Test: `internal/sandbox/session/helpers_test.go`

**Interfaces:**
- Produces: `type resourceSupervision struct { Resizer msb.SandboxResizer; BootMaxMiB uint32 }`.
- Produces: `func supervisorConfig(opts options.RunOptions, bootMaxMiB uint32) autogrow.Config` — zero when disabled; otherwise `autogrow.ResolveCeiling(bootMaxMiB, options.ParseMemory(opts.Memory), options.ParseMemory(opts.MemoryAutogrowMax))`.
- Produces: `runAttach`/`runGuardedAttach` take `supervision resourceSupervision`.

- [x] **Step 1: Write the failing test**

Add `TestAttachStartsSupervisorWhenEnabled`: a prepared session whose fake resizer records calls, opts `MemoryAutogrowEnabled: true`, `Memory: "4G"`, and an observer that yields a tripped 4 GiB sample. Run the attach path (the existing fake seams) and assert one `ModifyWithResizeTracking` call with `MemoryMiB: 4301`. Add `TestAttachSkipsSupervisorWhenDisabled` (no call).

- [x] **Step 2: Run test to verify it fails**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/session -run 'TestAttachStartsSupervisor|TestAttachSkipsSupervisor' -v`
Expected: FAIL (supervisor not started / undefined).

- [x] **Step 3: Implement the wiring**

In `Run` and `Shell`, build `resourceSupervision{Resizer: ses.Resizer(), BootMaxMiB: ses.BootMaxMemoryMiB()}` and pass it through `runAttach`/`runGuardedAttach`. Inside the attach closure, before starting the watcher, create `supervisor := autogrow.Start(ctx, supervision.Resizer, supervisorConfig(opts, supervision.BootMaxMiB), ui)`; pass `supervisor.Observe` to `startPressureWatcher`. After `summary := stopPressure()`, call `outcome := supervisor.Stop()`, log each step and stop reason at verbose level, and keep `outcome` for the post-session stage (Task 11).

- [x] **Step 4: Run tests to verify they pass**

Run the same command, then the package's attach tests.
Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/sandbox/session
git commit -m "feat(session): supervise live memory in the attach path"
```

---

### Task 10: Config-write surface for a non-string value and a re-read

**Files:**
- Modify: `internal/sandbox/resourceproposal/proposal.go`
- Test: `internal/sandbox/resourceproposal/proposal_test.go`
- Modify: `internal/viperconfig/setting_writer.go`
- Test: `internal/viperconfig/setting_writer_test.go`

**Interfaces:**
- Produces: `resourceproposal.PersistSetting(..., value any, ...)` (widened from `string`; existing callers unchanged).
- Produces: `viperconfig.SettingValue(paths configpaths.ConfigPaths, slug, key string) (any, bool)` — the value the highest-precedence file layer that sets `key` holds.

- [x] **Step 1: Write the failing tests**

`TestPersistSettingWritesBool`: write `true` to `memory-autogrow.enabled` and assert the YAML value is a boolean. `TestSettingValueReadsTheOwnerLayer`: a project file sets `memory: 12G`, the user file sets `8G`; assert `SettingValue` returns `"12G"` and a missing key returns `false`.

- [x] **Step 2: Run tests to verify they fail**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/viperconfig ./internal/sandbox/resourceproposal -run 'TestPersistSettingWritesBool|TestSettingValueReads' -v`
Expected: FAIL.

- [x] **Step 3: Implement**

Widen `PersistSetting`'s value parameter and `writeApprovedProjectSetting` to `any`. Add `SettingValue` beside `LayerSettingOwner`, walking `ConfigLayers` backwards with `configdecode.FindFile`/`DecodeFile` and returning the dotted lookup (reuse `mapSetsKey`'s descent; add a value-returning sibling).

- [x] **Step 4: Run tests to verify they pass**

Run the same command. Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/viperconfig/setting_writer.go internal/viperconfig/setting_writer_test.go internal/sandbox/resourceproposal
git commit -m "feat(config): write non-string settings and re-read a key"
```

---

### Task 11: Enable and make-permanent offers

**Files:**
- Create: `internal/sandbox/resourceproposal/autogrow_offer.go`
- Test: `internal/sandbox/resourceproposal/autogrow_offer_test.go`
- Modify: `internal/sandbox/resourceproposal/detect.go`
- Test: `internal/sandbox/resourceproposal/detect_test.go`
- Modify: `internal/sandbox/prepare/reconfig.go`
- Modify: `internal/sandbox/session/run_pressure.go`
- Modify: `internal/sandbox/session/run.go`
- Test: `internal/sandbox/session/run_pressure_test.go`

**Interfaces:**
- Produces: `MemoryLimits` gains `AutogrowEnabled bool` and `AutogrowMaxMiB uint32`.
- Produces: `func OfferEnableAutogrow(k state.Key, opts options.RunOptions, paths configpaths.ConfigPaths, appliedMiB, bootMaxMiB uint32, ui termio.UI) bool`.
- Produces: `func OfferPermanentRaise(k state.Key, grownMiB uint32, opts options.RunOptions, paths configpaths.ConfigPaths, ui termio.UI) string`.
- `presentMemoryRaise` calls `OfferEnableAutogrow` after the raise decision when `!limits.AutogrowEnabled`, using the accepted `newMiB` (or the current limit on decline) as the ceiling basis.
- `offerMemoryRaiseAfterAttach` returns the persisted value.

- [x] **Step 1: Write the failing tests**

`TestPresentMemoryRaiseOffersEnable` (hit, auto-grow disabled, decline raise, accept enable → `memory-autogrow.enabled: true` written); `TestPresentMemoryRaiseSkipsEnableWhenEnabled`; `TestOfferPermanentRaiseWritesMemory`; `TestOfferPermanentRaiseSkipsWhenAlreadyConfigured` (the file already holds a value ≥ the target); `TestOfferPermanentRaiseShadowedByEnv` (warn, no write); `TestOfferPermanentRaiseNonInteractive` (no prompt, no write). Use `termiotest` and the existing temp config helpers.

- [x] **Step 2: Run tests to verify they fail**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/resourceproposal ./internal/sandbox/session -run 'Enable|PermanentRaise' -v`
Expected: FAIL.

- [x] **Step 3: Implement the offers**

`OfferEnableAutogrow`: non-interactive → verbose and false; compute the ceiling with `autogrow.ResolveCeiling(bootMaxMiB, appliedMiB, options.ParseMemory(opts.MemoryAutogrowMax))`; `DiscardTypeAhead`; `Confirm` with the ceiling explanation; persist `memory-autogrow.enabled` as `true` with `SetByFlag=false`. `OfferPermanentRaise`: skip when `grownMiB == 0`, when `grownMiB <= options.ParseMemory(opts.Memory)`, or when `viperconfig.SettingValue(paths, slug, "memory")` parses to ≥ `grownMiB`; otherwise confirm and `PersistSetting` the `memory` size. Wire the enable call into `presentMemoryRaise` on every path that detected a hit, including the shadowed and boot-max explanations (after the raise decision). In `runGuardedAttach`, after the memory and disk offers, call `OfferPermanentRaise` when the outcome grew and `offerMemoryRaiseAfterAttach` persisted nothing. Change `offerMemoryRaiseAfterAttach` to take `bootMaxMiB` and use it instead of the package-level `bootMaxMemoryMiB()` host read; pass `supervision.BootMaxMiB` from the attach path. Pass the two new `MemoryLimits` fields from `prepare/reconfig.go` and `session/run_pressure.go`.

- [x] **Step 4: Run tests to verify they pass**

Run the same command, then the full `resourceproposal` package.
Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/sandbox/resourceproposal internal/sandbox/prepare/reconfig.go internal/sandbox/session/run_pressure.go
git commit -m "feat(resourceproposal): offer auto-grow and permanence"
```

---

### Task 12: OOM at the explicit auto-grow ceiling

**Files:**
- Modify: `internal/sandbox/resourceproposal/autogrow_offer.go`
- Modify: `internal/sandbox/resourceproposal/detect.go`
- Test: `internal/sandbox/resourceproposal/autogrow_offer_test.go`

**Interfaces:**
- Produces: `func OfferCeilingRaise(k state.Key, currentCeilingMiB, bootMaxMiB uint32, opts options.RunOptions, paths configpaths.ConfigPaths, ui termio.UI) string` — prompts for a new `memory-autogrow.max`, validates it is above the ceiling and at or below the boot max, and persists it.

- [x] **Step 1: Write the failing tests**

`TestPresentMemoryRaiseAtExplicitCeilingRaisesTheCeiling`: live limit 5120, explicit max 5120, boot max 8192; assert the written key is `memory-autogrow.max` with a value > 5120 and that `memory` was not written. `TestPresentMemoryRaiseAtBootMaxExplains`: explicit 8192, boot max 8192; assert a warning and no write. `TestPresentMemoryRaiseAtDerivedCeilingRaisesMemory`: derived ceiling 6144, live 6144; assert the normal `memory` raise is offered. `TestPresentMemoryRaiseAtExplicitCeilingNonInteractive`: non-interactive UI answers nothing and writes nothing.

- [x] **Step 2: Run tests to verify they fail**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/resourceproposal -run 'AtExplicitCeiling|AtBootMax|AtDerivedCeiling' -v`
Expected: FAIL.

- [x] **Step 3: Implement**

In `presentMemoryRaise`, compute `ceiling, source := autogrow.ResolveCeiling(...)` before the existing suggestion. When auto-grow is enabled and `limits.CurrentMiB >= ceiling`: for `CeilingExplicit` below the boot max, run the ceiling raise and skip the memory raise; for `CeilingBootMax`, warn and mark the hit answered; for `CeilingDerived`, fall through (raising `memory` lifts the derived ceiling). Reuse `askRaise` with the ceiling offer's labels.

- [x] **Step 4: Run tests to verify they pass**

Run the same command. Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/sandbox/resourceproposal
git commit -m "feat(resourceproposal): raise the explicit ceiling after an OOM"
```

---

### Task 13: Supervise and scan in the serve-only path

**Files:**
- Modify: `internal/sandbox/session/run.go`
- Modify: `internal/sandbox/session/run_pressure.go`
- Test: `internal/sandbox/session/run_pressure_test.go`

**Interfaces:**
- `runServeOnlySession` gains `opts options.RunOptions` and `supervision resourceSupervision`.
- `runServeOnly` gains `k state.Key`, `opts options.RunOptions`, and `supervision resourceSupervision`.

- [x] **Step 1: Write the failing test**

`TestServeOnlyRunsSupervisorAndLogScan`: a fake sandbox whose `Logs` returns one OOM line and whose metrics trip; run the serve-only body with a cancelled context; assert one resize call and that the OOM raise/enable offer ran. `TestServeOnlySkipsPromptsWhenNonInteractive`: assert no prompt and no config write.

- [x] **Step 2: Run test to verify it fails**

Run: `CGO_ENABLED=1 go test -tags microsandbox_ffi_path ./internal/sandbox/session -run TestServeOnlyRuns -v`
Expected: FAIL (no watcher/supervisor in serve-only).

- [x] **Step 3: Implement**

In `runServeOnly`, start `autogrow.Start` and `startPressureWatcher` exactly as the attach path does. After `<-ctx.Done()`, stop the watcher and the supervisor, then call `offerMemoryRaiseAfterAttach` with a zero `pressureSummary` (log scan only; no witnessed headroom trip) and `supervision.BootMaxMiB`, and `OfferPermanentRaise` when the outcome grew and the repair offer persisted nothing. Run this before returning to `withClientSession`, so it happens before the lease release and reap. Thread `opts` and `supervision` from `Run` through `runServeOnlySession`.

- [x] **Step 4: Run tests to verify they pass**

Run the same command, then the session package.
Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/sandbox/session
git commit -m "feat(session): supervise memory in serve-only"
```

---

### Task 14: Docs, changelog, and the full gate

**Files:**
- Modify: `docs/configuration/launcher.md`
- Modify: `docs/troubleshooting.md`
- Create: `changelog.d/<n>.added.md`

- [x] **Step 1: Document the keys**

Add `memory-autogrow.enabled` and `memory-autogrow.max` to the launcher config table with their env vars (`AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED`, `AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX`) and defaults. Extend the memory-pressure section: opt-in, off by default, the derived ceiling (`memory + 50 %`, capped at the boot maximum), the 5 % steps at 80 % used / 1 GiB free, grow-only, the make-permanent offer, and that serve-only also supervises.

- [x] **Step 2: Document the troubleshooting path**

In `docs/troubleshooting.md`, near the existing OOM offer, add the auto-grow explanation and when to raise `memory-autogrow.max` instead of `memory`.

- [x] **Step 3: Add the changelog fragment**

Create `changelog.d/<n>.added.md` (use the issue number 965 until the PR number is known) with one user-facing sentence: opt-in automatic memory growth during a session, with an explanation of the ceiling and a make-permanent prompt.

- [x] **Step 4: Run the formatting and lint gates**

Run: `make fmt && make lint`
Expected: no changes from `fmt`, lint clean.

- [x] **Step 5: Run the full check**

Run: `make check`
Expected: all targets PASS, including the doc-link and brain checks.

- [x] **Step 6: Commit**

```bash
git add docs/configuration/launcher.md docs/troubleshooting.md changelog.d
git commit -m "docs: describe opt-in memory auto-grow"
```

---

## Self-review notes

- Spec coverage: enablement (4), ceilings (5, 7, 12), trigger (1, 6, 8), step/apply/teardown (3, 6), host budget (6), attach and serve-only scope (9, 13), offers (11, 12, 13), persistence (10, 11), reporting (9), docs (14).
- Review Focus tests live in Tasks 1, 3, 6, 11, and 12 as noted.
- Type names used across tasks: `msb.SandboxResizer`, `resize.ApplyLiveChange`, `autogrow.ResolveCeiling`, `autogrow.StepMiB`, `autogrow.Config`, `autogrow.Outcome`, `resourceproposal.MemoryLimits.AutogrowEnabled`, `resourceproposal.MemoryLimits.AutogrowMaxMiB`, `viperconfig.SettingValue`.

