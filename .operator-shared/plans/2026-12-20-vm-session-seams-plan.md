# Narrow VM/session seams and shared run orchestration Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Narrow the `prepare`/`vm`/`session` run seams to typed request/result values, remove the getter-mirror prepared-session interface, share the common `Run`/`Shell` setup sequence, and unify agent-version precedence.

**Architecture:** `prepare` maps only the fields each `vm` capability reads into VM-owned request structs with VM-owned seam records; `prepare.Session` exports its structured result and lifecycle methods; `session` consumes that result directly and runs both commands through one setup helper with an explicit cleanup stack; one pure precedence function drives preview and real version resolution while persistence and upgrade prompting stay in `resolveBuildVersion`.

**Tech Stack:** Go 1.27, microsandbox (`msb`) client, `termio` UI seams, repository test harnesses (`make fmt`/`make lint`/`make check`).

**Spec:** [specs/architecture/vm-session-seams.md](../specs/architecture/vm-session-seams.md)

## Global Constraints

- Behavior stays unchanged: lifecycle stage order/owners/trace (`specs/vm/lifecycle.md`), preview read-only output, attach/serve-only behavior, skip-VM messages, and teardown order.
- `vm` requests carry only fields the capability reads; no `options.RunOptions` field or embedding, no duplicate `Seams`, and no shared mutable stage state.
- `prepare.Session` exposes structured data; `session` defines no method-per-field mirror interface, and the prepared result never carries/boxes `options.RunOptions`.
- Use `make fmt`/`make lint` (never `go fmt`/`go vet`); focused test commands use `-tags microsandbox_ffi_path`; keep gomutant/return-zero annotations when signatures move.
- Follow TDD order: write the failing test, run it red, implement, run green, commit per task.

## Review Focus

- Preview/no-upgrade-checker parity: an agent without an upgrade checker must keep its recorded version without consulting the image label, and preview must never persist a label-recovered version. (Task 1)
- Complete VM input mapping: every `RunOptions` field the VM creation/setup path reads (resources, network, ports, mounts, worktree, readiness timeouts, serve-only settings, and seam callbacks) must arrive in the new requests; a dropped field must not silently change create/reconcile/setup behavior. (Tasks 2 and 3)
- Teardown and skip-VM ordering: shared setup must keep `Cleanup` registered before command-owned cleanup, stop the host opener before `Cleanup`, close `Run`'s learn session after `Cleanup`, skip `Attach` tracing under skip-VM, and preserve each command's skip message. (Task 5)
- Prepared-session lifecycle: `ReleaseStartupKeepAlive` remains idempotent and reports the first stop error; `Cleanup` releases the keeper and detaches only when a sandbox exists; session tests can still inject a release failure. (Task 4)
- Import boundaries: `vm` stays free of `options.RunOptions`, `detached` receives only the daemon health callback it uses, and no generated/test double remains that re-implements the prepared-session interface. (Tasks 2–4)

---

### Task 1: Single agent-version precedence

**Files:**
- Modify: `internal/sandbox/prepare/upgrade.go`
- Modify: `internal/sandbox/prepare/preview.go`
- Tests: `internal/sandbox/prepare/upgrade_test.go`, `internal/sandbox/prepare/preview_test.go`

**Interfaces:**
- Consumes: `ResolveAgentVersionForBuild(k state.Key, requestedVersion string) (string, bool)`, `currentAgentVersion(k state.Key) string`, `existingAgentVersion(ctx, dclient, slug, agent) (string, bool)`, `state.RecordAgentVersion(k state.Key, version string) error`.
- Produces:
  ```go
  // internal/sandbox/prepare/upgrade.go
  // resolveStaticAgentVersion owns the static precedence: user-provided agent ->
  // recorded version (pin ignored, label never read), explicit pin, image label
  // when an upgrade checker exists, recorded cache fallback.
  func resolveStaticAgentVersion(
      k state.Key,
      requestedVersion string,
      hasUpgradeChecker bool,
      imageVersion func() (string, bool),
  ) (version string, userProvided, recoveredLabel bool)
  ```
  `PreviewSandbox` calls it with `opts.ResolvedAgent.Upgrade != nil` and ignores `recoveredLabel`; `resolveBuildVersion` calls it and performs `state.RecordAgentVersion` when `recoveredLabel` is true. `previewAgentVersion` and `recoverAgentVersion` are removed.

- [ ] **Step 1: Write failing tests in `upgrade_test.go`.** Add `TestResolveStaticAgentVersionPrecedence` table covering:
  - user-provided agent (`seedAgentState` with `state.AgentSourceUser`, version `1.0.0`) with pin `9.9.9` and a label lookup that fatals if called: want `("1.0.0", true, false)`;
  - explicit pin `2.0.0` over recorded `1.0.0`, label lookup fatal-if-called: want `("2.0.0", false, false)`;
  - label `2.0.0` over recorded `1.0.0` with checker: want `("2.0.0", false, true)`;
  - recorded `1.0.0` fallback with label absent: want `("1.0.0", false, false)`;
  - empty recorded and absent label: want `("", false, false)`;
  - no upgrade checker with recorded `1.5.0` and label lookup fatal-if-called: want `("1.5.0", false, false)`.
- [ ] **Step 2: Add `TestPreviewSandboxWithoutUpgradeCheckerKeepsRecordedVersion` in `preview_test.go`.** Use `opts.ResolvedAgent = opencodeResolved(t)` with `opts.ResolvedAgent.Upgrade = nil`, seed recorded `1.5.0`, stub `withExistingAgentVersionValue(t, "2.0.0")`, use `absentImageDockerMock`/`noVolumeCreateMock`, and assert the preview reports `1.5.0` and leaves the state file unchanged.
- [ ] **Step 3: Run tests and verify they fail** on the missing function and on preview reporting the label for a checkerless agent:
  `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run 'TestResolveStaticAgentVersion|TestPreviewSandboxWithoutUpgradeChecker'`.
- [ ] **Step 4: Implement `resolveStaticAgentVersion` in `upgrade.go`** using the exact precedence above, with the image lookup invoked only after the user-provided/pin/checker gates. Replace `resolveBuildVersion`'s prefix with a call; keep its remaining branches in this order: user-provided/pin/no-checker early returns, `recoveredLabel` persistence via `state.RecordAgentVersion` with the existing `ui.Verbosef` on failure, empty baseline deferral, `NoRebuild` keep, then `pendingUpgrade`/prompt. Delete `recoverAgentVersion`; change `PreviewSandbox`/`previewAgentVersion` to call the shared function (keeping `PreviewSandbox`'s `UpgradeCheckSkipped` formula and no state writes).
- [ ] **Step 5: Run focused prepare tests and verify existing pin/user-provided/label/cache/upgrade tests stay green**, then commit:
  ```bash
  git add internal/sandbox/prepare/upgrade.go internal/sandbox/prepare/preview.go internal/sandbox/prepare/upgrade_test.go internal/sandbox/prepare/preview_test.go
  git commit -m "unify static agent version precedence"
  ```

---

### Task 2: Typed `vm.ProjectVMCreation` inputs

**Files:**
- Create: `internal/sandbox/vm/seams.go`
- Modify: `internal/sandbox/vm/vm_lifecycle.go`, `internal/sandbox/vm/vm_resources.go`, `internal/sandbox/prepare/prepare.go`
- Tests: `internal/sandbox/vm/vm_lifecycle_test.go`, `internal/sandbox/vm/vm_resources_test.go`, `internal/sandbox/prepare/prepare_test.go`

**Interfaces:**
- Consumes: `vm.EnsureProjectVM(ctx, creation)` and the VM creation call in `prepare.ensureVMStage`.
- Produces:
  ```go
  // internal/sandbox/vm/seams.go
  type CreationSeams struct {
      ProjectVMLock      func(options.ProjectVMKey) (func(), error)
      ProjectVMStartLock func(options.ProjectVMKey) (func(), error)
  }

  // internal/sandbox/vm/vm_lifecycle.go
  type ProjectVMConfig struct {
      Recreate        bool
      Network         network.Policy
      Memory          string
      TmpSize         string
      DiskSize        string
      WorkspaceQuota  string
      CPUs            uint8
      NestedVirt      bool
      IdleTimeout     time.Duration
      MaxLifetime     time.Duration
      Ports           []ports.PortMapping
      Mounts          mounts.Mounts
      ServeOnly       bool
      ServeHostPort   int
  }

  type ProjectVMCreation struct {
      Client       msb.Client
      DockerClient docker.Client
      Image        image.ImageInfo
      HomeVolume   string
      RepoPath     string
      Key          state.Key
      Existing     msb.SandboxHandle
      RepoSlug     string
      SkipVM       bool
      Env          envsecret.EnvSecrets
      UI           termio.UI
      Config       ProjectVMConfig
      Seams        CreationSeams
  }
  ```
  `projectVMLock(seams CreationSeams)` and `projectVMStartLock(seams CreationSeams)` take the narrow seam record; `resolveExistingVM`, `reconcileResources`, `buildModifyOptions` take `ProjectVMConfig` instead of `options.RunOptions`. Add in `prepare.go`:
  ```go
  func projectVMCreationFor(
      session sessionIdentity, imageInfo image.ImageInfo, home preparedHome,
      plan reconfigPlan, skipVM bool, opts options.RunOptions, ui termio.UI,
  ) vm.ProjectVMCreation
  ```
  mapping every `ProjectVMConfig` field and `vm.CreationSeams{ProjectVMLock: opts.Seams.ProjectVMLock, ProjectVMStartLock: opts.Seams.ProjectVMStartLock}`.

- [ ] **Step 1: Write failing mapping and construction tests.** Add `TestProjectVMCreationMapsVMInputs` in `prepare_test.go` asserting all `opts`-derived fields (including `Network`, `Recreate`, resources, `Ports`, `Mounts`, `ServeOnly`, `ServeHostPort`, `IdleTimeout`, `MaxLifetime`, `CPUs`, `NestedVirt`, and the two seam callbacks) land in the returned `vm.ProjectVMCreation`, and identity/image/home/skip fields come from their stage inputs. Update `vm_lifecycle_test.go` helper `missingVMCreation` and existing literals to use `Config`/`CreationSeams` so the package compiles against the new shape.
- [ ] **Step 2: Run focused tests and verify failure**:
  `go test -tags microsandbox_ffi_path ./internal/sandbox/vm ./internal/sandbox/prepare -run 'TestProjectVMCreation|TestEnsureProjectVM'`.
- [ ] **Step 3: Implement the request/config/seam types and switch `vm_lifecycle.go`/`vm_resources.go`** to read `creation.Config` and `creation.Seams`; update `reconcileResourceConfig`/`buildModifyOptions` callers and tests to pass `ProjectVMConfig`.
- [ ] **Step 4: Update all VM creation literals and field mutations in `vm_lifecycle_test.go`** (`creation.Options.X` → `creation.Config.X`, `Seams: options.Seams{...}` → `Seams: CreationSeams{...}`), remove now-unused `options` imports, and verify no `options.RunOptions` remains in `internal/sandbox/vm` production files. Run `go test -tags microsandbox_ffi_path ./internal/sandbox/vm ./internal/sandbox/prepare`.
- [ ] **Step 5: Commit**:
  ```bash
  git add internal/sandbox/vm internal/sandbox/prepare/prepare.go internal/sandbox/prepare/prepare_test.go
  git commit -m "narrow project VM creation inputs"
  ```

---

### Task 3: Typed `vm.SandboxSetup` inputs

**Files:**
- Modify: `internal/sandbox/vm/seams.go`, `internal/sandbox/vm/setup_sandbox.go`, `internal/sandbox/detached/daemon.go`, `internal/sandbox/prepare/prepare.go`
- Tests: `internal/sandbox/vm/setup_sandbox_test.go`, `internal/sandbox/vm/setup_sandbox_flow_test.go`, `internal/sandbox/detached/daemon_test.go`, `internal/sandbox/prepare/prepare_test.go`

**Interfaces:**
- Produces:
  ```go
  // internal/sandbox/vm/seams.go
  type SetupSeams struct {
      HookInteractive func() bool
      DaemonHealth    func(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) (string, int, error)
  }

  // internal/sandbox/vm/setup_sandbox.go
  type SandboxSetup struct {
      Key               state.Key
      Sandbox           msb.Sandbox
      Agent             agent.Resolved
      ConfigFiles       *reprovision.ConfigFiles
      UI                termio.UI
      Restart           bool
      Boot              VMBoot
      ImageDigest       string
      GuestCWD          string
      GuardProvisioning ProvisionGuard
      ServeOnly         bool
      Worktree          options.WorktreeSpec
      DockerReadyTimeout time.Duration
      DaemonReadyTimeout time.Duration
      Seams             SetupSeams
  }

  func SetUpSandbox(ctx context.Context, setup SandboxSetup) (string, error)
  ```
  `hookInteractiveFor(seam func() bool) bool`; `runBootPipeline(ctx, setup SandboxSetup)`; `restartDaemons(..., health func(context.Context, msb.Sandbox, guest.HTTPRequest) (string, int, error), readyTimeout time.Duration)`. `detached.EnsureDaemon` takes the health callback directly instead of `options.Seams`: `func EnsureDaemon(ctx, a agent.Resolved, serveOnly, force bool, sb msb.Sandbox, ui termio.Logger, health func(context.Context, msb.Sandbox, guest.HTTPRequest) (string, int, error), readyTimeout time.Duration) error` (nil uses `daemonHealthFunc`). Add in `prepare.go`:
  ```go
  func sandboxSetupFor(
      session sessionIdentity, sb msb.Sandbox, boot vm.VMBoot, plan reconfigPlan,
      imageInfo image.ImageInfo, opts options.RunOptions, ui termio.UI, guard vm.ProvisionGuard,
  ) vm.SandboxSetup
  ```
- [ ] **Step 1: Write failing tests.** Add `TestSandboxSetupMapsSetupInputs` in `prepare_test.go` asserting every `SandboxSetup` field (key/sandbox/agent/config/UI/restart/boot/digest/guest CWD/guard/serve-only/worktree/readiness timeouts/`HookInteractive`/`DaemonHealth`) maps from the stage inputs. Update `hookInteractiveFor` tests in `setup_sandbox_test.go` to the callback shape and add/update a detached `EnsureDaemon` test proving a nil health callback uses the production default and a set callback is called.
- [ ] **Step 2: Run tests and verify failure**:
  `go test -tags microsandbox_ffi_path ./internal/sandbox/vm ./internal/sandbox/detached ./internal/sandbox/prepare -run 'TestSandboxSetupMaps|TestHookInteractive|TestEnsureDaemon'`.
- [ ] **Step 3: Implement `SetupSeams`/`SandboxSetup`, rewrite `SetUpSandbox`/`runBootPipeline`/`restartDaemons` to read `setup`, and change `detached.EnsureDaemon` to take the health callback.** Update `setup_sandbox.go` to use `setup.Agent`, `setup.ServeOnly`, `setup.Worktree`, timeouts, and `setup.Seams.HookInteractive`/`DaemonHealth`.
- [ ] **Step 4: Update every `SetUpSandbox` call in `setup_sandbox_flow_test.go` and helpers** to `SetUpSandbox(ctx, SandboxSetup{...})` with `SetupSeams`; update `healthyOpencodeDaemon` and `setUpOpencodeSandbox` helper types; adapt `TestSetUpSandboxUsesTheThreadedResolvedAgent` to the single `Agent` field (drop the contradictory `options.Agent` premise). Update detached `daemon_test.go` helpers/calls to pass health funcs directly. Run `go test -tags microsandbox_ffi_path ./internal/sandbox/vm ./internal/sandbox/detached ./internal/sandbox/prepare`.
- [ ] **Step 5: Commit**:
  ```bash
  git add internal/sandbox/vm internal/sandbox/detached internal/sandbox/prepare/prepare.go internal/sandbox/prepare/prepare_test.go
  git commit -m "narrow sandbox setup inputs"
  ```

---

### Task 4: Structured prepared session result

**Files:**
- Modify: `internal/sandbox/prepare/prepare.go`, `internal/sandbox/session/run.go`, `internal/sandbox/session/host_opener.go`
- Tests: `internal/sandbox/prepare/prepare_test.go`, `internal/sandbox/prepare/prepare_sandbox_flow_test.go`, `internal/sandbox/prepare/prepare_sandbox_flow_integration_test.go`, `internal/sandbox/session/helpers_test.go`, `internal/sandbox/session/run_test.go`, `internal/sandbox/session/run_pressure_test.go`, `internal/sandbox/session/directory_load_test.go`, `internal/sandbox/session/host_opener_test.go`, `internal/sandbox/session/run_internal_test.go`

**Interfaces:**
- Produces in `prepare.go`:
  ```go
  type Session struct {
      Sandbox                msb.Sandbox
      Target                 string
      GuestCWD               string
      ServeHostPort          int
      ServePortDeferred      bool
      Key                    state.Key
      HomeVolume             string
      ImageDigest            string
      AppliedLimits          AppliedLimits
      Resizer                msb.SandboxResizer
      BootMaxMemoryMiB       uint32
      OfferBootMaxMemoryMiB  uint32
      LauncherHomeFiles      map[string][]byte
      HomeProvisioned        bool
      ProvisioningGeneration uint64
      StartupKeepAlive       func() error
  }
  func (s *Session) ReleaseStartupKeepAlive() error // idempotent; consumes StartupKeepAlive
  func (s *Session) Cleanup()                      // releases keeper, detaches Sandbox when non-nil
  ```
  Remove all field getters and the unread `name`/`cwd` fields; remove the `preparedSandbox` interface in `session`. `prepareSandbox` returns `(*prepare.Session, error)`;
  `releaseStartupKeeper`, `supervisionFor`, `applyAppliedLimits`, `startHostOpener`, and `recordManagedBaseline` take `*prepare.Session` (remove the `launcherHomeFiles` interface).
- [ ] **Step 1: Add failing lifecycle tests in `prepare_test.go`:** `TestSessionReleaseStartupKeepAliveIsIdempotent` asserting the stop callback runs once, returns its error on the first call, returns nil on the second; and update `TestSessionAccessors`/`TestNewSession*` to assert exported fields. Confirm `TestShellLogsStartupKeepAliveReleaseError`-style session tests will exercise `StartupKeepAlive` injection.
- [ ] **Step 2: Run prepare tests red** after changing a few references, or first write the new tests against fields/method behavior; expected failure is the missing exported fields/type changes:
  `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare -run 'TestSession|TestNewSession'`.
- [ ] **Step 3: Convert `prepare.Session` to the exported struct fields and update `newSession`/`PrepareSandbox` call sites and all prepare tests** (`s.Method()` → field access for `Sandbox`, `Key`, `Target`, `GuestCWD`, `ImageDigest`, `ServeHostPort`, `ServePortDeferred`, `HomeVolume`, `Resizer`, `BootMaxMemoryMiB`, `OfferBootMaxMemoryMiB`, `AppliedLimits`, `LauncherHomeFiles`, `HomeProvisioned`, `ProvisioningGeneration`; keep `Cleanup`/`ReleaseStartupKeepAlive` method calls).
- [ ] **Step 4: In `session`, delete `preparedSandbox` and `fakePrepared`; change `prepareSandbox` seam and all helper signatures to `*prepare.Session`.** Update `Run`/`Shell` field reads for this task without extracting the shared helper yet. Replace every `&fakePrepared{...}` construction with `&prepare.Session{...}` using the field mapping (`sb`→`Sandbox`, `limits`→`AppliedLimits`, `bootMaxMemoryMiB`→`BootMaxMemoryMiB`, `offerBootMaxMiB`→`OfferBootMaxMemoryMiB`, `launcherFiles`→`LauncherHomeFiles`, `homeProvisioned`→`HomeProvisioned`, `releaseStartupKeepAlive`→`StartupKeepAlive`) and add `prepare` imports where needed. Remove `fakePrepared` methods from `helpers_test.go`. Run `go test -tags microsandbox_ffi_path ./internal/sandbox/prepare ./internal/sandbox/session`.
- [ ] **Step 5: Commit**:
  ```bash
  git add internal/sandbox/prepare internal/sandbox/session
  git commit -m "return structured prepared session state"
  ```

---

### Task 5: Shared `Run`/`Shell` setup with explicit differences

**Files:**
- Create: `internal/sandbox/session/setup.go`
- Modify: `internal/sandbox/session/run.go`
- Tests: `internal/sandbox/session/setup_test.go`, `internal/sandbox/session/run_test.go`

**Interfaces:**
- Produces in `session/setup.go`:
  ```go
  type commandSetup struct {
      Session      *prepare.Session
      Sandbox      msb.Sandbox
      Key          state.Key
      Options      options.RunOptions
      Supervision  resourceSupervision
      SkipVM       bool
      cleanups     []func()
  }
  func (s *commandSetup) deferCleanup(clean func())
  func (s *commandSetup) Close() // reverse-order cleanups

  // setupCommand owns preview dispatch and the command-common setup:
  // preview -> beforePrepare -> prepareSandbox -> deferred maintenance ->
  // skip-VM early return -> Attach trace -> applyAppliedLimits -> supervision ->
  // between -> host-opener start. It returns (nil, true, err) for a preview;
  // callers defer setup.Close() on every non-nil setup, including skip-VM.
  func setupCommand(
      ctx context.Context,
      opts options.RunOptions,
      mode options.Mode,
      ui termio.UI,
      shell bool,
      skipMessage string,
      beforePrepare func(*options.RunOptions) func(),
      between func(*commandSetup),
  ) (*commandSetup, bool, error)
  ```
  Cleanups are appended in acquisition order: `beforePrepare` cleanup (learn `Close`), `Session.Cleanup`, `between` cleanup (notify watcher stop), host-opener stop; `Close` runs them in reverse.
- [ ] **Step 1: Write failing `setup_test.go` tests.** Add `TestCommandSetupCloseRunsCleanupsInReverseOrder` and `TestSetupCommandPreviewSkipsBeforePrepare` (a preview returns `done=true`, does not call `beforePrepare`/`prepareSandbox`); add `TestSetupCommandPrepareErrorRunsBeforePrepareCleanup` (a failing prepare runs the registered learn cleanup). Keep/update the existing Run/Shell tests that assert skip-VM messages, no Attach trace under skip-VM, startup-keeper release order and release-error logging.
- [ ] **Step 2: Run setup/run tests and verify failure**:
  `go test -tags microsandbox_ffi_path ./internal/sandbox/session -run 'TestCommandSetup|TestSetupCommand|TestRunDryRunVM|TestShellDryRunVM|TestRunReleasesStartup|TestShellReleasesStartup'`.
- [ ] **Step 3: Implement `commandSetup`/`setupCommand` in `setup.go` and migrate `Run`/`Shell` to it.**
  - `Run`: `beforePrepare` captures `base`, starts learn mode, overwrites `opts.Network`/`opts.SecretsLoaded`, and returns `learnRun.Close`; `between` runs the learn baseline and starts/injects the notify watcher cleanup via `setup.deferCleanup`; after the helper check `done`/`SkipVM`/`err`, `defer setup.Close()`, then keep the serve-only branch (using `setup.Supervision` and `releaseStartupKeeper`), directory-load wait, guarded attach, after-run and resume output.
  - `Shell`: nil `beforePrepare`/`between`; keep only the command-specific skip message `"dry-run: Would start interactive shell session"` and direct `runAttach` after releasing the startup keeper. Remove the now-unused `startHostOpener`/limit/supervision calls from the duplicated tails; `startDeferredMaintenance`, `Trace.Record(lifecycle.Attach)`, and preview dispatch live only in `setupCommand`.
- [ ] **Step 4: Run session + cmd CLI tests and verify all paths** (`Run`, `Shell`, preview, skip-VM, serve-only, learn, host-opener): `go test -tags microsandbox_ffi_path ./internal/sandbox/session ./cmd/agents-sandbox`.
- [ ] **Step 5: Commit**:
  ```bash
  git add internal/sandbox/session
  git commit -m "share run and shell setup orchestration"
  ```

---

### Task 6: Final gates, changelog, and plan cleanup

**Files:**
- Modify: `.operator-shared/specs/architecture/vm-session-seams.md` only if implementation reveals a missing durable clause
- Delete: `.operator-shared/plans/2026-12-20-vm-session-seams-plan.md`; remove its catalog entry from `.operator-shared/catalog.md`
- Create: `changelog.d/<PR-number>.changed.md` once the implementation PR number is known
- No `README.md`/`docs/` change: no user-visible behavior changes.

**Interfaces:**
- Consumes: Tasks 1–5.
- Produces: passing repository gates and updated brain map.

- [ ] **Step 1: Run formatting, lint, tests, compile gate, and docs/brain checks:** `make fmt`, `make lint`, `make check`, `make compile-all`, and `make check-docs`. Fix any findings; keep any changed tests aligned with the unit-file naming rules.
- [ ] **Step 2: Add the changelog fragment** `changelog.d/<PR-number>.changed.md` (per `specs/ci/changelog-fragments.md`) noting the internal seam narrowing with no behavior change; do not edit `CHANGELOG.md`.
- [ ] **Step 3: Compare the implementation against the spec** (`specs/architecture/vm-session-seams.md`) for mapping completeness, helper ownership, and lifecycle invariants; fold any durable gap into the spec.
- [ ] **Step 4: When the implementation lands, delete this plan and its catalog entry** so the brain retains only the durable spec.
- [ ] **Step 5: Commit** the changelog/spec/plan-cleanup changes together with `"finalize narrowed VM/session seams"`.

## Self-review notes

- Spec coverage: VM requests (Tasks 2–3), prepared result (Task 4), shared Run/Shell setup (Task 5), version precedence (Task 1), behavior/out-of-scope constraints (Global Constraints + Task 6).
- The spec remains the source of truth; this plan is deleted when the implementation lands.
- Mechanical test call-site work is concentrated in Tasks 2–4: `setup_sandbox_flow_test.go` (19 `SetUpSandbox` calls), `vm_lifecycle_test.go` (8 `ProjectVMCreation` literals), and session test files (56 `fakePrepared` constructions across five files).
