---
description: 'TDD implementation plan for #147: hook boot phases (`startup`, `docker`, `ready`), explicit hook `order`, detached runtime-owned hook jobs with stdin closed, docs, and specs.'
read_if: 'Executing or resuming #147; changing `homeconfig` hook parsing/sorting, `SetUpSandbox` hook phases, detached hook launches, or `JobSpec.StdinNull`.'
---

# Hook phases, detached hooks, and ordering Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add boot phases, explicit order, and launcher-owned detached jobs for `home:` hooks.

**Architecture:** `homeconfig` parses and sorts hook entries by `(phase, order, target)`. `vm.SetUpSandbox` runs each phase at its boot-pipeline boundary, launching `detached: true` hooks through `sb.ExecDetached` with `JobSpec.StdinNull` while keeping blocking hooks on the existing attach/stream path. `StartDockerdIfPresent` reports whether the image has Docker so docker-phase hooks can warn when it is off. Docs and the durable hook spec state the new contract.

**Tech Stack:** Go 1.27, microsandbox Go SDK jobs seam, Jekyll docs, Operator brain.

**Spec:** `.operator-shared/plans/2026-12-19-hook-phases-design.md`

## Global Constraints

- `hook:` accepts exactly `startup`, `docker`, `ready`; `detached` and `order` are valid only with `hook`; `order` is an integer default `0`.
- Sort key is `(phase rank startup < docker < ready, order, resolved VM target)`. `order` never crosses phases.
- Hooks run only when `boot.Booted()`; never on connect to a running VM or on the config-restart path, for every phase and detached hooks too.
- Blocking hooks keep interactive-attach when stdin and stdout are terminals and not `--serve-only`, otherwise streaming exec with stdin closed; no fallback from failed attach to exec; failures warn.
- Detached hooks use `sb.ExecDetached`, same command/user/HOME shape as blocking hooks, `StdinNull: true`, never attach or wait, close the job handle after launch, and are never killed/restarted by the launcher.
- Docker-phase hooks run with warning when the image has no Docker engine, and never run when dockerd startup fails. Ready-phase hooks never run when daemon startup fails.
- Use `make fmt`/`make lint` (never `go fmt`/`go vet`); tests run with `-tags microsandbox_ffi_path`.

## Review Focus

- Multiple hooks across phases with equal or differing `order`: phase dominates, then order, then target path; existing manifests with no `order` keep their target order. (Task 1)
- Detached hook launch: no `ExecStream`/attach, stdin closed (`StdinNull`), correct user/HOME/command shape, job handle closed not killed, launch failure only warns and later hooks run. (Tasks 4, 5)
- Docker edge cases: docker-phase hook runs with a warning when the image has no `dockerd`, but setup aborts before that hook when dockerd startup fails; ready-phase hooks are skipped when daemon startup fails. (Tasks 3, 5)
- VM liveness gates: a connected VM (no boot) skips all hook phases including detached jobs, and the restart path still restarts only the daemon. (Task 5)
- Project-trust approvals: `detached`/`order` appear in the projection only when set, so existing approvals stay valid while enabling either forces re-approval. (Task 2)

---

### Task 1: Home-config hook phases, `detached`, and `order`

**Files:**
- Modify: `internal/homeconfig/homeconfig.go`
- Modify: `internal/homeconfig/homeconfig_test.go`
- Modify: `internal/sandbox/reprovision/config_files_test.go` (expected `HookSpec` literals)

**Interfaces:**
- Produces in `internal/homeconfig`:
  ```go
  type HookPhase string

  const (
      HookPhaseStartup HookPhase = "startup"
      HookPhaseDocker  HookPhase = "docker"
      HookPhaseReady   HookPhase = "ready"
  )

  type Entry struct {
      Source    string
      Hook      HookPhase
      Root      bool
      KeepLogin bool
      Detached  bool
      Order     int
  }

  type HookSpec struct {
      Target     string
      Source     string
      HasShebang bool
      Root       bool
      Phase      HookPhase
      Detached   bool
      Order      int
  }
  ```
- `parseEntryMapping` validates `hook` against `startup|docker|ready` (`hook must be "startup", "docker", or "ready", got %q`), parses `detached` as bool (`detached must be a boolean`), parses `order` as an integer (`order must be an integer`), and rejects either key when `hook` is absent (`detached requires hook`, `order requires hook`). `order` accepts `int`, `int64`, `uint64` in int range, and integral `float64` in range (JSON decode); reject fractional/out-of-range/other types with the same integer error.
- `BuildHooks` includes every non-empty `hook` entry, copies `Phase`, `Detached`, and `Order` into `HookSpec`, and sorts by `(phase rank, order, target)`. Treat an empty `HookSpec.Phase` as `startup` for sorting.

- [ ] **Step 1: Write failing tests in `internal/homeconfig/homeconfig_test.go`.**
  - Update `TestParseHomeSectionRejectsInvalidEntries`: unknown hook error now names all three phases; add cases for non-boolean `detached`, non-integer `order`, `detached: true` without `hook`, and `order: 1` without `hook`. Add a structured-entry test covering `hook: docker`, `detached: true`, `order: 10`, and a JSON file with `"order": 10` (whole float accepted); reject `order: 1.5`.
  - Update `TestParseHomeSectionStructuredEntry` and all `HookSpec` expectations to include `Phase`.
  - Add `TestBuildHooksSortsByPhaseOrderThenTarget`: hooks across all three phases with explicit orders and targets; assert startup hooks come first, within a phase lower `order` wins, ties use target path, and a large order on `startup` still precedes `docker`.
  - Update `TestHookSpecLess` to table cases for phase, order, and target.
  - Update expected `HookSpec` in `internal/sandbox/reprovision/config_files_test.go` (`Phase: homeconfig.HookPhaseStartup`).
- [ ] **Step 2: Run focused tests and verify failure.** Run: `go test -tags microsandbox_ffi_path ./internal/homeconfig ./internal/sandbox/reprovision`. Expected: compile/assertion failures for missing fields/validation.
- [ ] **Step 3: Implement parsing, validation, `HookSpec` fields, and sorting in `internal/homeconfig/homeconfig.go`.** Update comments to describe hooks/phases rather than startup-only hooks.
- [ ] **Step 4: Run focused tests and verify pass.** Same command as Step 2; expected PASS.
- [ ] **Step 5: Commit.** `git add internal/homeconfig internal/sandbox/reprovision/config_files_test.go` and commit `"add hook phases, detached flag, and order to home config"`.

---

### Task 2: Render new home options in the project-trust projection

**Files:**
- Modify: `internal/projecttrust/projection.go`
- Modify: `internal/projecttrust/projection_test.go`

**Interfaces:**
- Consumes `homeconfig.Entry.{Detached, Order}` from Task 1.
- `manifestEntries` keeps its existing base format `%s ← %q hook=%q root=%t`, appends ` detached` when `entry.Detached`, and appends ` order=<n>` when `entry.Order != 0` (in that order). Entries with neither render exactly as before.

- [ ] **Step 1: Write failing test `TestManifestEntriesRenderDetachedAndOrderOnlyWhenSet` in `internal/projecttrust/projection_test.go`.** Use a manifest with one unchanged entry, one `Detached: true`, and one `Order: 10`; assert exact rendered strings including the unchanged legacy form.
- [ ] **Step 2: Run test to verify failure.** Run: `go test -tags microsandbox_ffi_path ./internal/projecttrust -run TestManifestEntries -v`. Expected: FAIL on missing suffixes.
- [ ] **Step 3: Extend `manifestEntries` in `internal/projecttrust/projection.go`.**
- [ ] **Step 4: Run tests and verify pass.** Run: `go test -tags microsandbox_ffi_path ./internal/projecttrust`. Expected: PASS.
- [ ] **Step 5: Commit.** `git add internal/projecttrust` and commit `"expose detached and order in home manifest trust projection"`.

---

### Task 3: Return Docker presence from `StartDockerdIfPresent`

**Files:**
- Modify: `internal/sandbox/detached/dockerd.go`
- Modify: `internal/sandbox/detached/dockerd_test.go`
- Modify: `internal/sandbox/vm/setup_sandbox.go` (adapt the call site only)

**Interfaces:**
- Produces:
  ```go
  // StartDockerdIfPresent returns whether the image contains dockerd, plus
  // any startup error. An absent binary is (false, nil); a binary present in
  // an image whose startup/readiness fails is (true, err).
  func StartDockerdIfPresent(ctx context.Context, sb msb.Sandbox, ui termio.Logger, readyTimeout time.Duration) (bool, error)
  ```

- [ ] **Step 1: Update `dockerd_test.go` call sites and add assertions.** Every existing call accepts the bool; `TestStartDockerdIfPresentNoDockerdBinary` asserts `(false, nil)`, while ready/already-running/start-failure cases assert `present == true`; binary-check shell error asserts `false` and the error.
- [ ] **Step 2: Run tests and verify compile/failure.** Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/detached -run TestStartDockerd`. Expected: FAIL because the signature is unchanged.
- [ ] **Step 3: Implement the `(bool, error)` return in `dockerd.go` and adapt the single caller in `vm.SetUpSandbox` to discard the bool for now (`_, dockerErr := detached.StartDockerdIfPresent(...)`).**
- [ ] **Step 4: Run focused tests and verify pass.** Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/detached ./internal/sandbox/vm -run 'TestStartDockerd|TestSetUpSandboxStopsWhenDockerdCannotStart'`. Expected: PASS.
- [ ] **Step 5: Commit.** `git add internal/sandbox/detached internal/sandbox/vm/setup_sandbox.go` and commit `"report dockerd presence from StartDockerdIfPresent"`.

---

### Task 4: Close detached-job stdin via `JobSpec.StdinNull`

**Files:**
- Modify: `internal/sandbox/msb/requests.go`
- Modify: `internal/sandbox/msb/translate.go`
- Modify: `internal/sandbox/msb/translate_test.go`

**Interfaces:**
- Produces `JobSpec.StdinNull bool`. `jobExecOptions` appends `msbSdk.WithExecStdinNull()` after the exec options when `StdinNull` is true, so it overrides the SDK's default retained stdin pipe and `StdinPipe: true` if both are set. Update the `JobSpec`/`jobExecOptions` doc comments to remove the "false is not expressible" note.

- [ ] **Step 1: Add failing test `TestJobExecOptionsProjectsStdinNull` in `internal/sandbox/msb/translate_test.go`.** Assert zero `JobSpec` still yields 0 options, `JobSpec{StdinNull: true}` yields 1, and `JobSpec{ExecRequest: ExecRequest{User: "dev", StdinPipe: true}, StdinNull: true}` yields 3 options (User, StdinPipe, StdinNull) with the stdin-null option emitted last so it overrides the piped default.
- [ ] **Step 2: Run test and verify failure.** Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/msb -run TestJobExecOptions`. Expected: FAIL because the field does not exist.
- [ ] **Step 3: Add `StdinNull` to `JobSpec` in `requests.go` and append `msbSdk.WithExecStdinNull()` in `jobExecOptions` in `translate.go`.**
- [ ] **Step 4: Run tests and verify pass.** Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/msb`. Expected: PASS.
- [ ] **Step 5: Commit.** `git add internal/sandbox/msb` and commit `"allow closing stdin on detached jobs"`.

---

### Task 5: Execute hook phases and detached hooks in `SetUpSandbox`

**Files:**
- Modify: `internal/sandbox/vm/setup_sandbox.go`
- Modify: `internal/sandbox/vm/setup_sandbox_test.go`
- Modify: `internal/sandbox/vm/setup_sandbox_flow_test.go`
- Modify: `internal/sandbox/options/seams.go` (comment only: `HookInteractive` covers blocking hooks)

**Interfaces:**
- Consumes `homeconfig.HookPhase`/`HookSpec` from Task 1 and `StartDockerdIfPresent` bool from Task 3 and `msb.JobSpec.StdinNull` from Task 4.
- Produces in package `vm`:
  ```go
  func runHooksInPhase(ctx context.Context, sb msb.Sandbox, hooks []homeconfig.HookSpec, phase homeconfig.HookPhase, ui termio.UI, interactive bool) bool
  func runStartupHooks(ctx context.Context, sb msb.Sandbox, hooks []homeconfig.HookSpec, ui termio.UI, interactive bool) bool // startup-phase wrapper for existing tests/callers
  func runDetachedHook(ctx context.Context, sb msb.Sandbox, phase homeconfig.HookPhase, target, command string, args []string, user, home string, ui termio.UI)
  ```
  `runHooksInPhase` selects hooks whose normalized phase matches (empty phase normalizes to `startup`), preserves slice order, and returns true only when an interactive blocking hook is interrupted. Blocking logs/warnings name the phase: `running <phase> hook <target> (as <user>, via <command>)`, `<phase> hook <target> failed: …`; startup text is unchanged for existing tests. New phase names are `docker` and `ready`.
  Detached hooks log `starting detached <phase> hook <target> (as <user>, via <command>)`, call `sb.ExecDetached(ctx, command, args, msb.JobSpec{ExecRequest: msb.ExecRequest{User: user, Env: map[string]string{"HOME": home}}, StdinNull: true})`, warn `detached <phase> hook <target> failed: <err>` on launch error, and close the returned job handle (verbose `closing detached <phase> hook <target> handle failed: <err>`); they never call `ExecStream`/`AttachWith` and never wait.
  `SetUpSandbox` computes `interactive := hookInteractiveFor(seams) && !opts.ServeOnly` once, runs `startup` hooks when `boot.Booted()`, calls `StartDockerdIfPresent`, then when `boot.Booted()` warns for each docker-phase hook when `!dockerPresent` with `docker hook <target>: the runner image has no Docker engine; running it anyway` and runs the `docker` phase, calls `EnsureDaemon`, then when `boot.Booted()` runs the `ready` phase, then `ResolveTarget`. Any phase returning true returns `&ExitError{Code: interruptedExitCode}`.

- [ ] **Step 1: Write failing unit tests in `setup_sandbox_test.go`.**
  - `TestRunHooksInPhaseRunsOnlyMatchingPhase`: hooks across `startup`/`docker`/`ready` plus an empty-phase hook; assert each phase executes only its own hooks in order.
  - `TestRunHooksInPhaseLaunchesDetachedHook`: table for shebang, no-shebang, and root; assert `ExecDetachedCalls` has the expected command/args, `Spec.User`, `Spec.Env["HOME"]`, and `Spec.StdinNull == true`; assert no `ExecStreamCmd`/`AttachCmd`; assert the returned `MockJob` had `DidClose` and not `DidKill`. Include a case with `interactive=true` proving detached still ignores interactivity.
  - `TestRunHooksInPhaseDetachedFailureWarnsAndContinues`: first detached launch returns an error, second command/hook still runs, warning contains target and error; optionally a close error is verbose and non-fatal.
- [ ] **Step 2: Write failing flow tests in `setup_sandbox_flow_test.go` using a small recording wrapper around `*msbtest.MockSandbox` and stubbed health seams.**
  - `TestSetUpSandboxRunsHookPhasesInBootOrder`: record events for a startup blocking hook, dockerd binary check, docker readiness probe, docker hook, daemon health probe, and ready hook; assert the exact order `startup → dockerd check/readiness → docker hook → daemon health → ready hook`.
  - `TestSetUpSandboxWarnsAndRunsDockerHookWhenDockerIsOff`: dockerd-check result false; docker-phase hook still executes and warning is `docker hook /home/dev/.docker.sh: the runner image has no Docker engine; running it anyway`.
  - `TestSetUpSandboxSkipsDockerPhaseHooksWhenDockerdFails`: reuse the dockerd-failure mock with docker/ready hooks; assert setup wraps `docker startup`, and no docker/ready hook runs.
  - `TestSetUpSandboxSkipsReadyPhaseHooksWhenDaemonFails`: daemon start failure with a ready hook; assert setup fails and the ready hook did not run.
  - `TestSetUpSandboxSkipsAllHookPhasesOnConnectedVM`: startup/docker/ready hooks on `VMBootConnected`; assert no `ExecStream` and no hook `ExecDetached` call.
  - `TestSetUpSandboxLaunchesDetachedHookAndContinues`: booted VM with a detached hook; assert one detached call for the hook with `StdinNull`, no stream call for it, job closed, and setup completes into the daemon/attach path.
- [ ] **Step 3: Run focused tests and verify failure.** Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm -run 'TestRunHooksInPhase|TestSetUpSandbox.*(Hook|Docker|Detached|Ready)'`. Expected: compile/assertion failures.
- [ ] **Step 4: Implement in `setup_sandbox.go`:** extract hook launch shape (`command/args/user/home`), wrap `runStartupHooks` onto `runHooksInPhase(startup)`, add phase filtering and detached launch, thread the `StartDockerdIfPresent` presence bool into the docker-phase warning, and preserve the existing restart/connect gates.
- [ ] **Step 5: Run the vm package and reprovision/prepare flow tests and verify pass.** Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm ./internal/sandbox/prepare ./internal/sandbox/reprovision`. Expected: PASS.
- [ ] **Step 6: Commit.** `git add internal/sandbox/vm internal/sandbox/options/seams.go` and commit `"run hooks in boot phases and launch detached hooks"`.

---

### Task 6: Docs, durable spec, and plan cleanup

**Files:**
- Modify: `docs/configuration/home-provisioning.md`
- Modify: `docs/configuration/secrets.md`
- Modify: `.operator-shared/specs/vm/startup-hooks.md`
- Modify: `.operator-shared/specs/vm/lifecycle.md` (setup-sandbox stage summary)
- Modify: `.operator-shared/specs/configuration/project-config-trust.md` (manifest projection fields if it names them; otherwise no change)
- Delete when finalized: `.operator-shared/plans/2026-12-19-hook-phases-design.md`, `.operator-shared/plans/2026-12-19-hook-phases-plan.md`
- Modify: `.operator-shared/catalog.md` (remove the two plan entries on finalization)

- [ ] **Step 1: Rewrite `docs/configuration/home-provisioning.md` to the implemented contract.** Document `hook: startup|docker|ready`, `detached: true`, `order`, deterministic ordering `(phase, order, target)`, the boot-only rule, the Docker-off warning, and `--serve-only`/terminal prompting behavior. Replace the “Services start after the hooks” poll recipe with the `hook: docker` preload example (`docker pull` as a normal foreground hook) and update the VPN example to `detached: true` with an `exec openfortivpn …` script (no `setsid`, no `/tmp` log redirect). State detached hooks cannot prompt and that MFA/password needs a provisioned file/secret or a preceding blocking hook.
- [ ] **Step 2: Update `docs/configuration/secrets.md`.** Point Docker-dependent hook guidance at `hook: docker` instead of waiting/polling. Rewrite the opencode2 Copilot credential example as a foreground `hook: ready` script: remove the `--foreground` wrapper, `setsid -f`, polling loop, and `/tmp` log redirect; keep the direct daemon API calls and failure messages, and state it needs `curl`/`jq` but no `setsid`.
- [ ] **Step 3: Rewrite `.operator-shared/specs/vm/startup-hooks.md`** to the design's durable clauses: hook phase config/ordering, phase placement in `SetUpSandbox`, boot-only/restart gates, Docker-off warning vs dockerd-start-abort, interactive/streaming/no-fallback rules, detached job launch/stdin-null/non-interactive/close/no-auto-restart/idle behavior, and `HookInteractive` seam scope. Update its frontmatter description/read_if. Update `lifecycle.md`'s `setup-sandbox` stage summary and, if `project-config-trust.md` describes the home manifest projection, add the new fields.
- [ ] **Step 4: Run docs/brain gates.** Run: `make check-docs`. Expected: PASS (fix links/frontmatter/catalog as reported). Then remove the two plan docs and their catalog entries and rerun `make check-docs`.
- [ ] **Step 5: Commit.** `git add docs/configuration .operator-shared` and commit `"document hook phases, detached hooks, and ordering"`.

---

## Execution handoff

When opening the PR, add `changelog.d/<PR-number>.added.md` for the new hook phases and `detached` mode (the changelog slug gate requires the actual PR number), and run `make check` before finalizing.
