---
description: 'TDD implementation plan for the #1380/#1384 devtool architecture slices: context runner, proc error contract, command registry, dependency seams, cleanup-merged-branches port.'
read_if: 'Executing the devtool architecture plan: removing legacy git seams, unifying proc errors, registry-driven cmd/devtool, normalized deps, porting cleanup-merged-branches.'
---

# Devtool Architecture Follow-ups — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Collapse the devtool port's duplicate seams onto one context-aware process/git/gh layer, one error contract, one command registry, explicit deps, and finish with the `cleanup-merged-branches` Go port.

**Architecture:** Each task is an independent PR slice. Tasks 1–4 preserve CLI behavior; Task 5–7 add `internal/devtool/cleanup` + `devtool cleanup-merged-branches` behind the existing parity harness and delete the shell script only after parity passes.

**Tech Stack:** Go stdlib (`context`, `io`, `os`, `time`), `golang.org/x/term`, `internal/devtool/{proc,git,gh,poll,changed,release,cleanup}`, existing `cmd/devtool` and `test/scripts` (`RunDevtool`) harnesses.

**Spec:** `.operator-shared/plans/2026-12-30-1384-devtool-architecture.md`

## Global Constraints

- Preserve every existing command's output, help text, diagnostics, flags, and exit codes; Slice 5 must match `scripts/cleanup-merged-branches.sh` exactly, including JSON shape.
- Git/gh failures keep propagating captured stderr and exit status; signaled children preserve `proc.Error.Signaled`.
- Do not add `changed-files`, `changed-packages`, `changed-targets`, or `release-branch` to `cancellationAwareCommands`.
- No `os.Getenv` or `time.Now` in `internal/devtool` production code except `poll.Real` and `proc`'s real clock; no package-level command globals in `cmd/devtool` beyond existing function seams/`workingDirectory`/`nowEpoch`.
- Do not create a shared worktree-helper package for `cleanup`; do not port `with-run-lock.sh`, `hermetic-envelope.sh`, `surface-sweep.sh`, or `check.sh`.
- Each slice gets its own PR and `changelog.d/<PR>.<type>.md` fragment.

## Review Focus

- Legacy git callers: `changed`/`release` unit and integration tests, plus `cmd/devtool` seams, must compile against the new context signatures and still return the same stderr/status diagnostics.
- `proc` helpers: wrapped `*proc.Error`, `ExitCode <= 0` (maps to 1), plain errors, and `Signaled` must behave identically at every git/gh call site; `drift`'s no-merge-base heuristic must not treat a signaled git as no-merge-base.
- Registry: root help line order/format and the missing-subcommand comma list stay byte-identical; `scripts/devtool.sh`'s cancellation list matches registry entries.
- CodeRabbit wrapper: `DEVTOOL_REPO_ROOT` still reaches label filters through the command wrapper when set/empty; sweep usage-error timestamps use the injected clock.
- Cleanup safety: config worktree/branch protection, dirty/fresh worktrees, detached worktrees, non-TTY plan-before-abort, `--dry-run` zero mutations, and exact JSON/text output stay pinned by the converted parity tests.

---

### Task 1: Context-only git/make runner (Slice 1)

**Files:**
- Modify: `internal/devtool/proc/proc.go`, `internal/devtool/proc/proc_test.go`
- Modify: `internal/devtool/git/git.go`, `internal/devtool/git/context.go`, `internal/devtool/git/git_test.go`, `internal/devtool/git/context_test.go`
- Delete: `internal/devtool/git/testseam.go`, `internal/devtool/git/testseam_test.go`
- Modify: `internal/devtool/changed/changed.go`, `internal/devtool/changed/changed_test.go`, `internal/devtool/changed/changed_integration_test.go`
- Modify: `internal/devtool/release/release.go`, `internal/devtool/release/release_test.go`, `internal/devtool/release/release_integration_test.go`
- Modify: `cmd/devtool/main.go`, `cmd/devtool/main_test.go`, `cmd/devtool/main_integration_test.go`

**Interfaces:**
- Produces in `proc`:
  - `type Runner interface { Run(ctx context.Context, argv []string, opts Options) (Output, error) }`
  - `type RunnerFunc func(context.Context, []string, Options) (Output, error)` with `Run`
  - `func Default() Runner`
- Produces in `git`: `func HeadExistsContext(ctx context.Context, runner Runner, repo string) bool`; delete `Run`, `MergeBase`, `IsRepository`, `HeadExists`, `SetCommand`, and the `processCommand`/`runCommand`/`newExecCommand`/`commandExitCode` helpers. Keep `CommandError`, `Stderr`, `ExitStatus` until Task 2.
- Produces in `changed`:
  - `func Files(ctx context.Context, runner git.Runner, opts Options) ([]string, error)`
  - `func Packages(ctx context.Context, runner git.Runner, repo, base string, mode Mode, tags ...string) ([]string, error)`
  - `func FullTargets(ctx context.Context, runner proc.Runner, repoRoot, makeCommand string) ([]string, error)`
- Produces in `release`: `func LatestBranch(ctx context.Context, runner git.Runner, repo string) (Branch, bool, error)`.
- `cmd/devtool` seams become: `gitIsRepository = git.IsRepositoryContext`, `gitHeadExists = git.HeadExistsContext` (both `func(context.Context, git.Runner, string) bool`), `changedFiles = changed.Files`, `changedPackages = changed.Packages`, `changedFullTargets = changed.FullTargets`, `releaseLatestBranch = release.LatestBranch`.

- [ ] **Step 1: Write failing tests for the new runner surface**

In `proc_test.go`, add `TestRunnerFuncAndDefault`: `RunnerFunc` forwards argv/context/options and returns the scripted output/error; `Default().Run(ctx, []string{"printf", "x"}, Options{})` returns `Output{Stdout: "x"}`. In `context_test.go`, add `TestHeadExistsContext` for an existing HEAD (`rev-parse --verify --quiet HEAD` succeeds) and an unborn HEAD (fails). In `changed_test.go`, update helpers so `stubGit` returns a `git.Runner` value passed explicitly to `Files`/`Packages`; replace `stubMake` with a `proc.RunnerFunc` returning output for argv `["make", ...]`. In `release_test.go`, replace `stubGit` with a returned `git.Runner` passed to `LatestBranch`. Update integration tests to call `changed.Files(context.Background(), devtoolgit.DefaultRunner(), ...)`, `changed.Packages(context.Background(), devtoolgit.DefaultRunner(), ...)`, `changed.FullTargets(context.Background(), proc.Default(), ...)`, and `release.LatestBranch(context.Background(), devtoolgit.DefaultRunner(), repo)`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/proc ./internal/devtool/git ./internal/devtool/changed ./internal/devtool/release`
Expected: FAIL (missing `Runner`/`RunnerFunc`/`Default`/`HeadExistsContext`; signature mismatches; `SetCommand` still referenced by old tests).

- [ ] **Step 3: Implement the runner and migrate packages**

Add `proc.Runner`/`RunnerFunc`/`Default` over `Run`. In `git/context.go`, add `HeadExistsContext` calling `runner.Run(ctx, repo, "rev-parse", "--verify", "--quiet", "HEAD")`. Delete the legacy git functions and test seam files; drop `os/exec`/`bytes` imports that become unused (retain `exec.ExitError` handling in `Stderr`/`ExitStatus` for Task 2). Migrate `changed.Files` to `runner.Run(ctx, repo, ...)`, preserving `ErrUnresolvableBase` when `merge-base`/empty output fails, and call `git.HeadExistsContext` for local mode. Implement `FullTargets` with `proc.Run(ctx, append([]string{makeCommand}, args...), proc.Options{Env: env, Grace: 0})`, using `output.Stdout` and returning the error unchanged. Migrate `release.LatestBranch` to `runner.Run(ctx, repo, "for-each-ref", ...)`. Update `git/git_test.go` by deleting tests for removed functions while keeping `TestStderr`/`TestExitStatus` until Task 2.

- [ ] **Step 4: Run package tests to verify they pass**

Run: `go test ./internal/devtool/proc ./internal/devtool/git ./internal/devtool/changed ./internal/devtool/release`
Expected: PASS; `git` package tests use only context runners.

- [ ] **Step 5: Update cmd/devtool wiring and tests**

Thread `ctx` into `runChangedFiles`, `runChangedPackages`, `runChangedTargets`, and `runReleaseBranch`; call seams with `ctx` and `git.DefaultRunner()`/`proc.Default()`. Update `testSeams` field types and `withSeams` defaults in `main_test.go`, and all seam assertions in `main_test.go`/`main_integration_test.go` to the new signatures. In `main_integration_test.go`, replace direct `changed.Files`/`changed.Packages`/`release.LatestBranch` calls with the context forms.

- [ ] **Step 6: Verify CLI and commit**

Run: `go test ./cmd/devtool ./test/scripts -run 'TestChanged|TestReleaseBranch|TestDevtool' && make test-changed MODE=local` (or `go test ./cmd/devtool ./internal/devtool/... ./test/scripts`).
Expected: PASS.
Commit:
```bash
git add internal/devtool/proc internal/devtool/git internal/devtool/changed internal/devtool/release cmd/devtool
git commit -m "refactor(devtool): route git and make through context runners"
```

---

### Task 2: Shared process error contract (Slice 2)

**Files:**
- Modify: `internal/devtool/proc/proc.go`, `internal/devtool/proc/proc_test.go`
- Delete: `internal/devtool/git/git_test.go` `CommandError` cases (or delete file if empty)
- Modify: `internal/devtool/git/context.go`, `internal/devtool/git/context_test.go`, `internal/devtool/gh/gh.go`, `internal/devtool/gh/gh_test.go`
- Modify all callers: `internal/devtool/{backport,changed,changelog,coderabbit,checks,drift,enqueue,prreview,rebase}/*.go`, `cmd/devtool/main.go`, `cmd/devtool/main_test.go`

**Interfaces:**
- Produces in `proc`:
  - `func Stderr(err error) string` — `*Error.Stderr`, wrapped `*Error`, or `*exec.ExitError.Stderr`, else `""`.
  - `func ExitStatus(err error) int` — `*Error.ExitCode`/`exec.ExitError.ExitCode()` clamped to `>= 1`, else `1`.
  - `func Signaled(err error) bool` — true for `*Error{Signaled: true}` (including wrapped).
- Removes: `git.CommandError`, `git.Stderr`, `git.ExitStatus`, `git.IsSignaledCommandError`, `signaledCommandError`, `gh.CommandError`, `gh.Stderr`, `gh.ExitStatus`.

- [ ] **Step 1: Write failing proc helper tests**

Add table tests in `proc_test.go`: `TestHelpers` covering `*Error{Stderr:"boom",ExitCode:128,Signaled:true}`, wrapped `%w`, `ExitCode:0`/`-1` → 1, plain error → `("",1,false)`, and `*exec.ExitError` with stderr/exit code. Assert `Signaled` only for a signaled `*Error`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/proc -run TestHelpers -v`
Expected: FAIL (helpers undefined).

- [ ] **Step 3: Implement helpers and delete duplicate error types**

Add helpers to `proc.go`. Change `git.runWithProc` to return `proc.Run`'s error unchanged (no `CommandError`/`signaledCommandError` conversion). Change `gh.defaultRunner` to return `proc.Error` unchanged. Delete the git/gh error types and helper functions. Replace every `git.Stderr`/`gh.Stderr` with `proc.Stderr`, every `git.ExitStatus`/`gh.ExitStatus` with `proc.ExitStatus`, and `git.IsSignaledCommandError` in `drift.isNoMergeBase` with `!proc.Signaled(err)`; keep `errors.AsType[*proc.Error]` where fields are inspected. Update `cmd/devtool/main.go` seam defaults to `proc.Stderr`/`proc.ExitStatus` and `main_test.go` defaults accordingly. Update tests to construct `*proc.Error` instead of `*git.CommandError`/`*gh.CommandError`.

- [ ] **Step 4: Add failing-git/gh contract tests**

In `git/context_test.go` assert a signaled `proc.Error` passes through with `Stderr`, `ExitCode`, and `Signaled` intact; in `gh/gh_test.go` assert both a normal failure (`HTTP 404`) and a signaled `proc.Error` pass through unchanged. In `drift_test.go` keep the no-merge-base test and add a signaled git failure that is not treated as no-merge-base.

- [ ] **Step 5: Run tests to verify all pass**

Run: `go test ./internal/devtool/... ./cmd/devtool ./test/scripts -run 'TestHelpers|TestContext|TestGH|TestDrift|TestBackport|TestChangelog|TestEnqueue|TestPrReview|TestChanged'`
Expected: PASS.
Commit:
```bash
git add internal/devtool cmd/devtool
git commit -m "refactor(devtool): share proc error handling across git and gh"
```

---

### Task 3: Command registry (Slice 3)

**Files:**
- Create: `cmd/devtool/registry.go`, `cmd/devtool/registry_test.go`
- Modify: `cmd/devtool/main.go`, `cmd/devtool/main_test.go`, all command wrapper files for the uniform handler signature
- Modify: `test/scripts/devtool_test.go`

**Interfaces:**
- Produces in `cmd/devtool`:
  - `type commandContext struct { ctx context.Context; args []string; stdout, stderr io.Writer; getenv func(string) string }`
  - `type command struct { name, helpLine string; cancellationAware bool; run func(commandContext) int }`
  - `var commands = []command{...}` in current root-help order, each `helpLine` exactly the current `rootHelp` line text.
- `rootHelp()` joins `commands[i].helpLine`; missing-subcommand text joins `commands[i].name`; dispatch looks up by name; `commandHonorsCancellation` reads the registry.

- [ ] **Step 1: Write failing registry tests**

In `registry_test.go`, add `TestRegistryCompleteness`: names non-empty/unique; each `helpLine` starts with `"  "+name` and appears exactly once in `rootHelp()` in registry order; `writeMissingSubcommand` lists names in the same order; `commandHonorsCancellation` matches every entry's flag; every entry's `run` is non-nil. In `main_test.go`, keep the existing exact root-help/missing-list assertions and help/usage tests; add a test that an unknown subcommand still prints `devtool: unknown subcommand: <name>` exit 2.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/devtool -run 'TestRegistry|TestRootHelp|TestMissing|TestUnknown' -v`
Expected: FAIL (`commands`/`rootHelp()`/new dispatch not present).

- [ ] **Step 3: Implement the registry and adapt handlers**

Replace `rootHelp`, `writeMissingSubcommand`, `dispatchStandaloneSubcommand`, the `dispatchSubcommand` switch, and `cancellationAwareCommands` with the registry table. Wrap each existing `run*` handler in a closure adapting `commandContext` to its current arguments (getting `ctx`, `args`, `stdout`, `stderr`, `getenv` from it); where a wrapper currently lacks `getenv`/`ctx`, add them now and thread from the closure. Preserve help short/long handling and exit statuses exactly.

- [ ] **Step 4: Update launcher sync test**

Rewrite `test/scripts/devtool_test.go`'s Go-side parser to read `cmd/devtool/registry.go` and extract `name:` plus `cancellationAware: true` entries; assert equality with `scripts/devtool.sh`'s `honors_cancellation` case list (both directions). Keep the test failing if the registry file or launcher function cannot be located.

- [ ] **Step 5: Run tests and commit**

Run: `go test ./cmd/devtool ./test/scripts -run 'TestRegistry|TestRun|TestCommand|TestDevtool'`
Expected: PASS.
Commit:
```bash
git add cmd/devtool test/scripts/devtool_test.go
git commit -m "refactor(devtool): drive commands from one registry"
```

---

### Task 4: Normalized dependency seams (Slice 4)

**Files:**
- Modify: `internal/devtool/checks/checks.go`, `internal/devtool/checks/checks_test.go`
- Modify: `internal/devtool/enqueue/enqueue.go`, `internal/devtool/enqueue/enqueue_test.go`
- Modify: `internal/devtool/coderabbit/allowance.go`, `internal/devtool/coderabbit/allowance_test.go`, `internal/devtool/coderabbit/sweep_test.go`
- Modify: `cmd/devtool/main.go`, `cmd/devtool/wait_for_checks.go`, `cmd/devtool/enqueue_pr.go`, `cmd/devtool/coderabbit_allowance.go`, `cmd/devtool/request_coderabbit.go`, `cmd/devtool/request_coderabbit_review.go`, and their `*_test.go`

**Interfaces:**
- `checks`:
  - `type Deps struct { GH gh.Runner; Clock poll.Clock; Sleeper poll.Sleeper }`
  - `func DefaultDeps() Deps` (production `gh.Default()`, `poll.Real{}`, `poll.Real{}`)
  - `func Wait(ctx context.Context, options Options, deps Deps, stdout, stderr io.Writer) int`
- `enqueue`:
  - `type Deps struct { GH gh.Runner; Gate prreview.GateEvaluator; GateDeps prreview.Deps; Sleeper poll.Sleeper }`
  - `func DefaultDeps() Deps`
  - `func Run(ctx context.Context, options Options, deps Deps, stdout, stderr io.Writer) int`; remove `GateDeps` from `Options`, remove the unused `Clock` parameter.
- `coderabbit.DefaultDeps`/`withDefaults`: `RepoRoot` is never read from process env; wrappers assign `deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")`.

- [ ] **Step 1: Write failing tests**

In `checks_test.go`/`enqueue_test.go`, update call sites to `Wait(ctx, options, checks.Deps{...}, stdout, stderr)` and `Run(ctx, options, enqueue.Deps{...}, stdout, stderr)`; add `TestDefaultDeps` for both asserting defaults are non-nil and don't panic. In `coderabbit/allowance_test.go`, add `TestDefaultDepsDoesNotReadEnv`: `t.Setenv("DEVTOOL_REPO_ROOT", "/from/env")` then `DefaultDeps().RepoRoot == ""`; keep explicit-RepoRoot tests. In `cmd/devtool/coderabbit_allowance_test.go`, assert the wrapper passes `RepoRoot="/trusted"` when `getenv("DEVTOOL_REPO_ROOT")` returns it and `""` when unset. In `request_coderabbit_review_test.go`, add a frozen-clock test that a usage error prints `12:34:56 <message>` using the injected deps clock rather than wall time.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/checks ./internal/devtool/enqueue ./internal/devtool/coderabbit ./cmd/devtool`
Expected: FAIL (signatures/Deps/env behavior unchanged).

- [ ] **Step 3: Implement deps changes and wrapper wiring**

Add `Deps` + `DefaultDeps` + `withDefaults` to `checks` and `enqueue`; move `enqueue.GateDeps` from `Options` to `Deps`; remove the unused clock. In `coderabbit`, stop reading env in `DefaultDeps`/`withDefaults`. Update command wrappers to call `checks.DefaultDeps()`/`enqueue.DefaultDeps()` and set `coderabbit.Deps.RepoRoot` from `getenv` in all three CodeRabbit commands. In `runRequestCoderabbitReview`, build deps before parsing and format parse-error timestamps with the same clock (`time.Now` removed). Update `main.go` seam call sites and all test stubs for the new signatures.

- [ ] **Step 4: Run tests and commit**

Run: `go test ./internal/devtool/checks ./internal/devtool/enqueue ./internal/devtool/coderabbit ./cmd/devtool ./test/scripts -run 'TestWait|TestChecks|TestEnqueue|TestCoderabbit|TestRequestCoderabbit|TestRun'`
Expected: PASS; `git grep -n 'os.Getenv\|time.Now' -- internal/devtool` shows only `poll.Real` and `proc`'s real clock.
Commit:
```bash
git add internal/devtool/checks internal/devtool/enqueue internal/devtool/coderabbit cmd/devtool
git commit -m "refactor(devtool): inject command dependencies from wrappers"
```

---

### Task 5: Cleanup eligibility and plan model (Slice 5, part 1)

**Files:**
- Create: `internal/devtool/cleanup/options.go`, `internal/devtool/cleanup/plan.go`, `internal/devtool/cleanup/eligibility.go`
- Create: `internal/devtool/cleanup/eligibility_test.go`, `internal/devtool/cleanup/main_test.go`

**Interfaces:**
- `type Options struct` with `DryRun, Force, AssumeYes, LocalOnly, RemoteOnly, NoGH, NoFetch, Quiet, Configure bool; OlderThan, StaleAfter, FreshAfter time.Duration; Excludes []string; Color, Format string`.
- `type Deps struct { Git git.Runner; GH gh.Runner; Clock poll.Clock; IsTerminal func() bool }`; `func DefaultDeps() Deps`.
- `type Entry struct { Kind, Path, Ref, Branch, Reason string; Remove, Stale, Fresh bool; Age time.Duration }`.
- `type Plan struct { Worktrees, Local, Remote []Entry }`.
- `func BuildPlan(ctx context.Context, options Options, deps Deps, stdout, stderr io.Writer) (Plan, int, bool)` — `bool` false means an operational error already printed with status; stdout carries any pre-plan warnings (`git fetch` warning).
- Helpers local to the package for worktree porcelain parsing, config-protection detection, merged proofs (ancestry, merged PR via gh, `git cherry`), age/fresh/exclude checks.

- [ ] **Step 1: Write failing eligibility tests with fake runners**

In `eligibility_test.go`, drive `BuildPlan` with fake `git.Runner`/`gh.Runner` and a fixed clock. Port the semantic cases currently pinned by `test/scripts/cleanup_merged_branches_test.go` as unit-level plan assertions: config worktree/branch protection (named, mirror branch, relative/absolute symlinks), dirty config worktree under force, merged worktree/branch removal, content containment (`git cherry`/merge-tree proofs), detached worktrees and dirty detached keep, fresh detached window, gh closed-unmerged PR not removal proof, non-target base PR, excluded globs, older-than/stale/fresh thresholds, remote-only/local-only scope, and no-gh mode. Assert `Entry.Remove`, `Reason`, `Stale`, `Fresh`, and group placement. Add failing-git cases asserting stderr propagation and status from the git error contract.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/cleanup -run TestBuildPlan -v`
Expected: FAIL (package/types/functions do not exist).

- [ ] **Step 3: Implement options and eligibility**

Translate the three eligibility passes from `scripts/cleanup-merged-branches.sh` into Go over `git.Runner`/`gh.Runner`, preserving the script's decision order and reasons. Parse worktree porcelain locally; resolve config protected paths/branches as the script does; use `proc`/`git`/`gh` error contract helpers. Keep all eligibility pure of interactive prompts and destructive calls.

- [ ] **Step 4: Run package tests and commit**

Run: `go test ./internal/devtool/cleanup -v`
Expected: PASS.
Commit:
```bash
git add internal/devtool/cleanup
git commit -m "feat(devtool): add cleanup eligibility plan"
```

---

### Task 6: Cleanup renderers, execution, and CLI (Slice 5, part 2)

**Files:**
- Create: `internal/devtool/cleanup/render.go`, `internal/devtool/cleanup/execute.go`, `internal/devtool/cleanup/render_test.go`, `internal/devtool/cleanup/execute_test.go`
- Create: `cmd/devtool/cleanup_merged_branches.go`, `cmd/devtool/cleanup_merged_branches_test.go`
- Modify: `cmd/devtool/registry.go`, `cmd/devtool/registry_test.go`

**Interfaces:**
- `func RenderText(plan Plan, options Options) string` and `func RenderJSON(plan Plan, options Options) ([]byte, error)` implementing the script's exact text/JSON output, color rules (`auto`/`always`/`never`, `NO_COLOR`), quiet mode, and remaining-inventory grouping.
- `func Execute(ctx context.Context, plan Plan, options Options, deps Deps, stdin io.Reader, stdout, stderr io.Writer) int` — handles confirmation/`--yes`/non-TTY abort, `--dry-run` (no mutations), and applies planned removals through `git.Runner` only.
- `runCleanupMergedBranches` parses the script's flags (including `--configure`) into `cleanup.Options`, builds `cleanup.DefaultDeps()` with `x/term` terminal detection, and runs `BuildPlan`/`Render*`/`Execute`.

- [ ] **Step 1: Write failing renderer/execution/CLI tests**

In `render_test.go`, pin exact text output (destructive plan vs remaining inventory, quiet, colors on/off) and JSON output for a representative plan; assert `color=never` and `NO_COLOR` emit no escapes. In `execute_test.go`, assert dry-run never calls a mutation runner; non-TTY without `--yes` prints the plan then exits 1; interactive `n` aborts and `y` executes; force/confirmation ordering matches the script. In `cmd/devtool/cleanup_merged_branches_test.go`, cover help, every flag mapping, `--configure` setting `fetch.prune` (or fake git call) and exiting 0, invalid values/unknown flags exit 2, and seam errors propagating stderr/status.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/cleanup ./cmd/devtool -run 'TestRender|TestExecute|TestCleanup' -v`
Expected: FAIL (renderers/execute/command not implemented).

- [ ] **Step 3: Implement renderers, execution, and CLI registration**

Implement exact text/JSON rendering from the script (Go JSON encoder, no jq). Implement confirmation and mutation paths using `git.Runner` calls for worktree remove/branch delete/remote delete; never touch prunable worktrees; emit the script's errors/statuses. Add the CLI wrapper and register `cleanup-merged-branches` in the Task 3 registry with help text matching the script's usage. `--configure` sets `fetch.prune=true` and exits 0 before any planning.

- [ ] **Step 4: Run tests and commit**

Run: `go test ./internal/devtool/cleanup ./cmd/devtool -run 'TestRender|TestExecute|TestCleanup|TestRegistry'`
Expected: PASS.
Commit:
```bash
git add internal/devtool/cleanup cmd/devtool
git commit -m "feat(devtool): add cleanup-merged-branches command"
```

---

### Task 7: Cleanup parity, wiring, and shell removal (Slice 5, part 3)

**Files:**
- Modify: `test/scripts/cleanup_merged_branches_test.go`
- Modify: `Makefile`, `internal/devtool/changed/changed.go`, `test/scripts/changed_targets_test.go`
- Modify: `docs/recipes/bare-worktrees.md`
- Modify: `.operator-shared/index/cmd.md`, `.operator-shared/index/tooling.md`, `.operator-shared/specs/ci/quality-gates.md`, `.operator-shared/specs/ci/ci-pipeline.md`, `.operator-shared/specs/testing/shell-script-harnesses.md`, `.operator-shared/guides/branch-worktree-cleanup.md`
- Delete: `scripts/cleanup-merged-branches.sh` (only after parity passes)

**Interfaces:**
- Consumes: `devtool cleanup-merged-branches` from Task 6 and `RunDevtool` from `test/scripts/runscript_helpers_test.go`.

- [ ] **Step 1: Convert the parity harness to `RunDevtool`**

Replace `runCleanupScript`/`runRepositoryScript` calls with `RunDevtool(t, <cwd>, env, append([]string{"cleanup-merged-branches"}, args...)...)`, preserving the repo fixtures, fake-gh env knobs, and every t.Run case. Add CLI contract cases for `--help`, usage errors exit 2, and a failing-git case asserting stderr/status propagation. Run against the Go command first while the shell script still exists:
`go test ./test/scripts -run TestCleanupMergedBranches -v`
Expected: PASS.

- [ ] **Step 2: Update wiring and delete the shell implementation**

Change `Makefile`'s `cleanup-branches` recipe to `./scripts/devtool.sh cleanup-merged-branches $(ARGS)` (keep `cleanup-branches-test` through `RunDevtool`). Remove `scripts/cleanup-merged-branches.sh` from the `internal/devtool/changed/changed.go` target map (keep `cleanup-branches-test` mapped to the new package/tests) and update `test/scripts/changed_targets_test.go` accordingly. Delete `scripts/cleanup-merged-branches.sh`.

- [ ] **Step 3: Update docs and record the #1384 decision**

Update the listed brain docs/guides and `docs/recipes/bare-worktrees.md` to name `devtool cleanup-merged-branches` / `make cleanup-branches`. In `.operator-shared/specs/ci/quality-gates.md`, record that `cleanup-merged-branches` moved to Go and that `with-run-lock.sh`, `hermetic-envelope.sh`, `surface-sweep.sh`, and `check.sh` remain bash with their revisit triggers.

- [ ] **Step 4: Verify and commit**

Run: `go test ./internal/devtool/cleanup ./test/scripts -run 'TestCleanupMergedBranches|TestChangedTargets' && make cleanup-branches-test && make check`
Expected: PASS; no tracked `scripts/cleanup-merged-branches.sh`; `make check-docs`/brain-check passes.
Add `changelog.d/<PR>.changed.md` describing the Go cleanup command and architecture cleanup as appropriate, then commit:
```bash
git add Makefile internal/devtool/cleanup internal/devtool/changed test/scripts docs .operator-shared changelog.d scripts/cleanup-merged-branches.sh
git commit -m "refactor(devtool): port cleanup-merged-branches to Go"
```
