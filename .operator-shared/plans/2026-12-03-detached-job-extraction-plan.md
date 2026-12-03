# Detached-Job Extraction Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move the runtime-owned detached-service recipe and its dockerd/agent-serve adapters out of `internal/sandbox/vm` into a new leaf package `internal/sandbox/detached`, with no behavior change.

**Architecture:** `vm` keeps VM lifecycle and setup; it calls `detached.StartDockerdIfPresent` and `detached.EnsureDaemon`. The guest account constants move to a tiny `internal/sandbox/guest` leaf so `detached` never imports `vm`. Existing behavioral tests move with their units and remain the regression suite.

**Tech Stack:** Go 1.27, `internal/sandbox/msb` test doubles (`msbtest`), `termio`/`termiotest`, `make check`.

**Spec:** `.operator-shared/plans/2026-12-03-detached-job-extraction-design.md`

## Global Constraints

- No behavior change: same marker values (`dockerd`, `agent-daemon`), `env` marker binary, marker-less fallback, default `ListJobs` query, already-stopped tolerance, readiness defaults (dockerd 30s/1s, daemon 60s/2s), verbose notes, error text, launch shape, users, and environment.
- `internal/sandbox/detached` must not import `internal/sandbox/vm` (no cycle; the compiler enforces it).
- Exported names from the new package are exactly `StartDockerdIfPresent` and `EnsureDaemon`; every other moved identifier stays unexported.
- `restartDaemons` stays in `vm`; it only calls `detached.EnsureDaemon`.
- Do the work in a dedicated git worktree, not the `/workspace/main` checkout.
- Run `make check` before finalizing; run `make fmt` if it reports formatting.
- Changelog fragment type is `changed` (allowed types: `added`/`changed`/`deprecated`/`docs`/`fixed`).

## Review Focus

- A marker-less helper left by an older launcher must still be killed by its binary fallback, and a helper with changed arguments must still match its marker. Pinned by the moved `TestDetachedHelperMarkerlessFallbackScope`, `TestDetachedHelperMatches`, and `TestKillJobsTargetsStaleHelperWithChangedArgs`.
- A job that exits before readiness must fail with its exit code and log tail, not time out opaquely. Pinned by moved `TestAwaitJobReadyCrashReturnsExitAndLogs` and `TestEnsureDaemonCrashSurfacesExitAndLogs`.
- A run-supplied readiness override (`docker-ready-timeout`, `daemon-ready-timeout`) must still beat the default. Pinned by moved `TestStartDockerdIfPresentUsesReadyTimeoutOverride` and `TestEnsureDaemonUsesReadyTimeoutOverride`.
- `--root` attach must still run as root after the account constant moves. Pinned by `TestRunAttachUsesAttachWithForRoot` in `internal/sandbox/session/run_test.go`.
- Dockerd's `daemon.json` handling, rootless prepare/cleanup, and storage-driver selection must not change. Pinned by the moved `TestDockerdArgs*`, `TestReadGuestDaemonConfig*`, and `TestStartDockerdPreparesTheRootlessRuntimeAsRoot`.

---

### Task 1: Extract the guest account identity

**Files:**
- Create: `internal/sandbox/guest/guest.go`
- Modify: `internal/sandbox/vm/setup_sandbox.go:23-27,81-84`
- Modify: `internal/sandbox/vm/provenance.go:65`
- Modify: `internal/sandbox/vm/nested_virt.go:24`
- Modify: `internal/sandbox/vm/dockerd.go:51,148,221,250,257,272,283`
- Modify: `internal/sandbox/vm/detached.go:223`
- Modify: `internal/sandbox/session/run.go:599`
- Test: existing `internal/sandbox/vm/*_test.go`, `internal/sandbox/session/run_test.go`
- Test edits: `internal/sandbox/vm/setup_sandbox_test.go:44,52,590,597`, `internal/sandbox/vm/nested_virt_test.go:27-28`, `internal/sandbox/vm/dockerd_test.go:502-503`

**Interfaces:**
- Produces: `guest.DefaultUser` (`const = "dev"`) and `guest.RootUser` (`const = "root"`), package `github.com/inoio/agents-sandbox/internal/sandbox/guest`.
- Removes: `vm.DefaultSandboxUser`, `vm.RootUser`.

- [ ] **Step 1: Create the guest package**

Create `internal/sandbox/guest/guest.go`:

```go
// Package guest holds the identity of the accounts the launcher uses inside the
// project VM.
package guest

// DefaultUser is the unprivileged account the agent and its setup run as.
const DefaultUser = "dev"

// RootUser is the VM root account, used for privileged setup steps.
const RootUser = "root"
```

- [ ] **Step 2: Replace the constants at every call site**

In `internal/sandbox/vm/setup_sandbox.go`, delete the `DefaultSandboxUser`/`RootUser` declarations and their comments; set the hook user with `guest.DefaultUser` and `guest.RootUser`. Add the `internal/sandbox/guest` import.

Replace the remaining references:

| File | Old | New |
|------|-----|-----|
| `vm/provenance.go` | `DefaultSandboxUser` | `guest.DefaultUser` |
| `vm/nested_virt.go` | `RootUser` | `guest.RootUser` |
| `vm/detached.go` | `DefaultSandboxUser` | `guest.DefaultUser` |
| `vm/dockerd.go` | `DefaultSandboxUser` (3 sites), `RootUser` (4 sites) | `guest.DefaultUser`, `guest.RootUser` |
| `vm/setup_sandbox_test.go` | `DefaultSandboxUser` (4 sites) | `guest.DefaultUser` |
| `vm/nested_virt_test.go` | `RootUser` (2 sites) | `guest.RootUser` |
| `vm/dockerd_test.go` | `RootUser` (2 sites) | `guest.RootUser` |
| `session/run.go` | `sandbox.RootUser` | `guest.RootUser` |

Add the `guest` import where used. `session/run.go` keeps its `sandbox` import for `ExitError`.

- [ ] **Step 3: Run the affected tests**

Run: `go test ./internal/sandbox/vm/ ./internal/sandbox/session/`
Expected: PASS (the behavior suites are unchanged; this step proves every reference moved).

- [ ] **Step 4: Commit**

```bash
git add internal/sandbox/guest/guest.go internal/sandbox/vm internal/sandbox/session/run.go
git commit -m "refactor(vm): move guest account identity into its own package"
```

---

### Task 2: Move the recipe and adapters into `internal/sandbox/detached`

This move is atomic: the recipe and both adapters reference each other's unexported identifiers, so the package only compiles once all four production files and their tests land together. Steps 1–4 are one unit; the first compile checkpoint is Step 5.

**Files:**
- Create: `internal/sandbox/detached/doc.go`
- Move: `internal/sandbox/vm/detached.go` → `internal/sandbox/detached/job.go`
- Move: `internal/sandbox/vm/detached_service.go` → `internal/sandbox/detached/service.go`
- Move: `internal/sandbox/vm/daemon.go` → `internal/sandbox/detached/daemon.go`
- Move: `internal/sandbox/vm/dockerd.go` → `internal/sandbox/detached/dockerd.go`
- Move: `internal/sandbox/vm/detached_test.go` → `internal/sandbox/detached/job_test.go`
- Move: `internal/sandbox/vm/detached_service_test.go` → `internal/sandbox/detached/service_test.go`
- Move: `internal/sandbox/vm/daemon_test.go` → `internal/sandbox/detached/daemon_test.go`
- Move: `internal/sandbox/vm/dockerd_test.go` → `internal/sandbox/detached/dockerd_test.go`
- Create: `internal/sandbox/detached/main_test.go`
- Create: `internal/sandbox/detached/helpers_test.go` (moved doubles plus duplicated shared fixtures)
- Modify: `internal/sandbox/vm/setup_sandbox.go` (call sites and `restartDaemons`)
- Modify: `internal/sandbox/vm/main_test.go` (drop moved captures/overrides)
- Modify: `internal/sandbox/vm/helpers_test.go` (remove moved doubles; add readiness helper)
- Modify: `internal/sandbox/vm/setup_sandbox_flow_test.go` (wrap every `options.RunOptions` literal)
- Modify: `internal/sandbox/vm/setup_sandbox_test.go` (pass readiness timeout to `restartDaemons`)

**Interfaces:**
- Consumes: `guest.DefaultUser`/`guest.RootUser` from Task 1.
- Produces (imported by `vm`):
  - `func StartDockerdIfPresent(ctx context.Context, sb msb.Sandbox, ui termio.Logger, readyTimeout time.Duration) error`
  - `func EnsureDaemon(ctx context.Context, a agent.Resolved, serveOnly, force bool, sb msb.Sandbox, ui termio.Logger, seams options.Seams, readyTimeout time.Duration) error`
- Produces (vm test helpers): `const testReadinessTimeout = 200 * time.Millisecond`; `func withTestReadiness(opts options.RunOptions) options.RunOptions`.

- [ ] **Step 1: Move the production files and rename the package**

```bash
mkdir -p internal/sandbox/detached
git mv internal/sandbox/vm/detached.go internal/sandbox/detached/job.go
git mv internal/sandbox/vm/detached_service.go internal/sandbox/detached/service.go
git mv internal/sandbox/vm/daemon.go internal/sandbox/detached/daemon.go
git mv internal/sandbox/vm/dockerd.go internal/sandbox/detached/dockerd.go
```

Change `package vm` to `package detached` in all four files. Create `internal/sandbox/detached/doc.go`:

```go
// Package detached runs the launcher's services as runtime-owned detached jobs.
// It owns the launch/readiness recipe (marker identity, stale-instance kill,
// health-probe readiness) and its two adapters: the rootless Docker engine and
// the agent serve daemon.
package detached
```

- [ ] **Step 2: Export the two adapter entry points**

Rename in `dockerd.go` and `daemon.go`:

```go
func StartDockerdIfPresent(ctx context.Context, sb msb.Sandbox, ui termio.Logger, readyTimeout time.Duration) error
func EnsureDaemon(ctx context.Context, a agent.Resolved, serveOnly, force bool, sb msb.Sandbox, ui termio.Logger, seams options.Seams, readyTimeout time.Duration) error
```

Update their doc comments' first word to the exported name. Update every in-package reference (the moved tests call them unqualified).

- [ ] **Step 3: Move the test files and their test doubles**

```bash
git mv internal/sandbox/vm/detached_test.go internal/sandbox/detached/job_test.go
git mv internal/sandbox/vm/detached_service_test.go internal/sandbox/detached/service_test.go
git mv internal/sandbox/vm/daemon_test.go internal/sandbox/detached/daemon_test.go
git mv internal/sandbox/vm/dockerd_test.go internal/sandbox/detached/dockerd_test.go
```

Change `package vm` to `package detached` in all four. Export rename in the tests: `startDockerdIfPresent` → `StartDockerdIfPresent`, `ensureDaemon` → `EnsureDaemon`.

From `internal/sandbox/vm/helpers_test.go`, move these into `internal/sandbox/detached/helpers_test.go` (delete them from `vm/helpers_test.go`): `nilResultDockerd`, `mockShellResp`, `healthy`, `unhealthy`, `fakeDaemonProvider`, `orderRecordingJob`, `dockerdStartSandbox`, `existsErrorFS`, `countingSandbox`, `commandErrorSandbox`, `assertDetachedHelperLaunch`.

From `internal/sandbox/vm/helpers_test.go`, duplicate (do not move) these into `detached/helpers_test.go` because staying `vm` tests still use them: `fakeAgent` and `userRecordingSandbox`. From `internal/sandbox/vm/main_test.go`, duplicate `opencodeAgent`, `opencodeResolved`, and `opencodeProvider`. Use distinct file-local copies in the new package; do not export a shared test package.

- [ ] **Step 4: Give the new package its TestMain and readiness capture**

Create `internal/sandbox/detached/main_test.go`:

```go
package detached

import (
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

// capturedDaemonReadyTimeout and capturedDaemonPollInterval hold the production
// declarations, captured before TestMain overwrites the vars for fast unit tests.
var (
	capturedDaemonReadyTimeout = daemonReadyTimeout
	capturedDaemonPollInterval = daemonPollInterval
)

func TestMain(m *testing.M) {
	daemonReadyTimeout = 200 * time.Millisecond
	daemonPollInterval = 10 * time.Millisecond
	dockerdReadyTimeout = 200 * time.Millisecond
	dockerdPollInterval = 10 * time.Millisecond
	mocks.InitFailFastMocks(m)
}
```

In `internal/sandbox/vm/main_test.go`, delete the `capturedDaemonReadyTimeout`/`capturedDaemonPollInterval` declarations and the four daemon/dockerd var assignments (and the now-unused `time` import); keep the hostfigures overrides, `opencodeAgent`/`opencodeResolved`/`opencodeProvider`, and `testVMKey`.

- [ ] **Step 5: Rewire `vm` and preserve fail-fast in its flow tests**

In `internal/sandbox/vm/setup_sandbox.go`, import `internal/sandbox/detached` and call `detached.StartDockerdIfPresent(ctx, sb, ui, opts.DockerReadyTimeout)` and `detached.EnsureDaemon(ctx, a, opts.ServeOnly, false, sb, ui, seams, opts.DaemonReadyTimeout)`. In `restartDaemons`, call `detached.EnsureDaemon(ctx, a, serveOnly, true, sb, ui, seams, readyTimeout)`. Keep the `docker startup: %w` wrapper and every message unchanged.

In `internal/sandbox/vm/helpers_test.go`, add the `time` and `internal/sandbox/options` imports and:

```go
const testReadinessTimeout = 200 * time.Millisecond

func withTestReadiness(opts options.RunOptions) options.RunOptions {
	opts.DockerReadyTimeout = testReadinessTimeout
	opts.DaemonReadyTimeout = testReadinessTimeout
	return opts
}
```

Wrap every `options.RunOptions{...}` literal in `internal/sandbox/vm/setup_sandbox_flow_test.go` (16 sites) with `withTestReadiness(...)`. In `internal/sandbox/vm/setup_sandbox_test.go`, replace the final `0` argument of each `restartDaemons(...)` call (4 sites, lines ~450, 464, 489, 506) with `testReadinessTimeout`.

- [ ] **Step 6: Run the moved and affected tests**

Run: `go test ./internal/sandbox/detached/ ./internal/sandbox/vm/ ./internal/sandbox/session/ ./internal/sandbox/guest/`
Expected: PASS. The moved suites are the behavior proof; no test intent changed.

- [ ] **Step 7: Commit**

```bash
git add internal/sandbox/detached internal/sandbox/vm
git commit -m "refactor(vm): extract the detached-job recipe into its own package"
```

---

### Task 3: Update contracts, indexes, and the changelog

**Files:**
- Modify: `.operator-shared/specs/vm/detached-jobs.md`
- Modify: `.operator-shared/specs/architecture/package-boundaries.md`
- Modify: `.operator-shared/index/sandbox.md`
- Modify: `.operator-shared/adr/0002-rootless-docker-engine.md`
- Modify: `.operator-shared/guides/vm-oom-crash-resilience.md`
- Create: `changelog.d/1007.changed.md`

**Interfaces:**
- Consumes: the final file layout from Task 2.
- Produces: no code.

- [ ] **Step 1: Repoint the detached-jobs contract**

In `.operator-shared/specs/vm/detached-jobs.md`:
- Change the `read_if` phrase `in internal/sandbox/vm` to `in internal/sandbox/detached (with the recipe's adapters) and internal/sandbox/guest (the account identity)`.
- Add one line to the Contract: the recipe and both adapters live in `internal/sandbox/detached`; `vm.SetUpSandbox` calls `detached.StartDockerdIfPresent`/`detached.EnsureDaemon`, and `restartDaemons` remains the VM setup policy that forces a restart.

Leave every behavioral clause unchanged.

- [ ] **Step 2: Record the new leaf in the package-boundaries contract**

In `.operator-shared/specs/architecture/package-boundaries.md`, add a section after the Run orchestration layer:

```markdown
## Detached-service leaf

`internal/sandbox/detached` owns the runtime-owned detached-job recipe (marker identity, stale-instance kill, health-probe readiness) and its two adapters, dockerd and the agent serve daemon. It is a leaf capability, not a VM action: the import direction is `vm` → `detached` → `msb`/`agent`/`options`, and `detached` must not import `vm`. Guest account identity (`guest.DefaultUser`, `guest.RootUser`) lives in the `internal/sandbox/guest` leaf so both packages share it.
```

Extend the `read_if` with: moving the detached-job recipe or its adapters, or the guest account constants.

- [ ] **Step 3: Update the sandbox index**

In `.operator-shared/index/sandbox.md`:
- Remove `daemon.go`, `dockerd.go`, `detached.go`, `detached_service.go` from the `vm/` entry and drop the sentence describing them.
- Add a `### detached/ — Runtime-owned detached services` entry: `job.go` (identity/marker, kill, readiness), `service.go` (the ensure-service recipe), `dockerd.go` (rootless engine adapter: args, daemon.json, storage driver, prepare/cleanup), `daemon.go` (agent serve adapter and health seam), with a pointer to `specs/vm/detached-jobs.md`.
- Add a `### guest/ — Guest account identity` entry for `guest.go`.

- [ ] **Step 4: Repoint the ADR and the resilience guide**

- `.operator-shared/adr/0002-rootless-docker-engine.md`: in the `read_if` and the Consequences bullet, change `vm/dockerd.go` to `detached/dockerd.go`.
- `.operator-shared/guides/vm-oom-crash-resilience.md`: change `internal/sandbox/vm/detached_service.go` to `internal/sandbox/detached/service.go`, and `ensureDaemon`/`startDockerdIfPresent` in the two current-location sentences to `detached.EnsureDaemon`/`detached.StartDockerdIfPresent`. Leave `vm.SetUpSandbox` as is.

- [ ] **Step 5: Add the changelog fragment**

Create `changelog.d/1007.changed.md` (rename to the actual PR number after opening it; verify the next number with `gh pr list --state all --limit 1 --json number -q '.[0].number'`):

```markdown
Moved the detached-job launch/readiness recipe and its dockerd and agent-serve adapters out of `internal/sandbox/vm` into `internal/sandbox/detached`; no behavior change.
```

- [ ] **Step 6: Verify the doc gates and commit**

Run: `ci/check-docs.sh && git diff --check`
Expected: PASS.

```bash
git add .operator-shared changelog.d
git commit -m "docs: record the detached-service package boundary"
```

---

### Task 4: Full gate and import check

**Files:** none (verification only).

- [ ] **Step 1: Prove the new leaf does not import `vm`**

Run: `go list -deps ./internal/sandbox/detached | grep 'internal/sandbox/vm'`
Expected: no output (exit 1 from `grep` is the pass).

- [ ] **Step 2: Format and run the gate**

Run: `make fmt && make check`
Expected: every target reports PASS and the summary ends `check: <n> targets in <t>s` with no failing target.

- [ ] **Step 3: Run the full suite once**

Run: `make test`
Expected: PASS.

- [ ] **Step 4: Commit any gate fixes**

```bash
git add -A
git commit -m "chore: satisfy the extraction gate"
```

Only commit if `make fmt`/`make check` produced changes; otherwise skip this step.
