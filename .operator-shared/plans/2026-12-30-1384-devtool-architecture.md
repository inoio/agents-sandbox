---
description: 'Implementation spec for #1380/#1384 devtool architecture follow-ups: one context-aware git/proc seam, one process error contract, a command registry, normalized deps, and the cleanup-merged-branches port.'
read_if: 'Implementing devtool architecture cleanup; removing legacy git API/seams, unifying proc/git/gh errors, registering cmd/devtool commands, normalizing Deps, or porting scripts/cleanup-merged-branches.sh.'
---

# Devtool architecture follow-ups and cleanup port (#1380, #1384)

Architecture review follow-up to [#1380](https://github.com/inoio/agents-sandbox/issues/1380). The ported commands in
`cmd/devtool` and `internal/devtool` are cleanly layered, but the port left overlapping seams. These slices are
independent PRs in the order below; each leaves the CLI behavior unchanged.

## #1384 decisions

- **Port `scripts/cleanup-merged-branches.sh`** to `internal/devtool/cleanup` + `devtool cleanup-merged-branches`
  (Slice 5). It is the only deferred script with real duplication and a `jq` dependency; the `git.Runner`/`gh.Runner`
  seams and the parity harness already cover it.
- **Keep in bash:** `with-run-lock.sh` (flock/heartbeat/signal semantics), `hermetic-envelope.sh` and
  `surface-sweep.sh` (environment/namespace/shell wrappers), and `check.sh` (job pool + TTY progress UI). Revisit each
  only if a concrete Go driver or repeated helper appears; for `check.sh`, if its progress/timing logic duplicates
  devtool process helpers.
- Record the final decision in `.operator-shared/specs/ci/quality-gates.md` with Slice 5.

## Slice 1 — one context-aware git and make runner

**Goal:** Every devtool git/make invocation goes through `internal/devtool/proc` under a context, with one runner seam.

**Contract:**

- `internal/devtool/git.Runner` is the only git interface. Delete the non-context API (`git.Run`, `git.MergeBase`,
  `git.IsRepository`, `git.HeadExists`, the `processCommand`/`runCommand`/`newExecCommand` helpers, and
  `git.SetCommand`). `git.DefaultRunner()` stays the production adapter over `proc.Run`.
- `changed.Files`, `changed.Packages`, and `release.LatestBranch` take `ctx context.Context` and `runner git.Runner`.
  `changed.FullTargets` takes `ctx` and a process runner, invoking `make` through `proc.Run` with the same environment
  and output semantics as today.
- Thread `ctx` from `runContext` to `changed-*` and `release-branch`; do not add these commands to
  `cancellationAwareCommands`.
- Preserve all command output, diagnostics, exit statuses, and the git stderr/exit-status propagation contract. A
  failing make keeps today's `changed-targets: cannot read CHECK_TARGETS from ...` exit 2.

**Implementation shape:**

- Add `proc.Runner` (`Run(ctx context.Context, argv []string, opts Options) (Output, error)`), a `proc.RunnerFunc`
  adapter, and `proc.Default()`. Use it for `changed.FullTargets`'s make seam; production still calls `proc.Run`.
- Update `cmd/devtool/main.go` seams and `cmd/devtool/*_test.go` fakes to the context signatures. Replace test uses of
  `git.SetCommand` with package-local fake `git.Runner` values; keep the real-git tests under `//go:build integration`
  and in `test/scripts`.

**Acceptance:** `go test ./internal/devtool/git ./internal/devtool/changed ./internal/devtool/release ./cmd/devtool
./test/scripts -run 'TestChanged|TestReleaseBranch|TestFullTargets'` and `make check`; no `SetCommand` or non-context
`git.Run(` remains.

## Slice 2 — one process error contract

**Goal:** `proc.Error` is the only failed-child error shape; stderr, exit status, and signaled state survive every
wrapper identically.

**Contract:**

- Delete `git.CommandError`, `git.Stderr`, `git.ExitStatus`, `git.IsSignaledCommandError`, `gh.CommandError`,
  `gh.Stderr`, `gh.ExitStatus`, and the `signaledCommandError` wrapper. Git and gh runners return `*proc.Error`
  directly from `proc.Run`, including `Signaled`.
- Add `proc.Stderr(err error) string`, `proc.ExitStatus(err) int`, and `proc.Signaled(err error) bool` (handling
  `*proc.Error` and `*exec.ExitError`). Switch every caller (`backport`, `changed`, `changelog`, `coderabbit`, `checks`,
  `drift`, `enqueue`, `prreview`, `rebase`, `cmd/devtool`) to those helpers. Error text stays package-appropriate
  (`git: ...`/`gh: ...` only where the current `Error()` emitted it); stderr output and exit codes are unchanged.
- Cancellation semantics are identical for git and gh: a signaled child reports `proc.Signaled(err) == true`, so
  `drift`'s no-merge-base heuristic and wait loops keep their behavior.

**Tests:** In `proc`, table-test the three helpers over `*proc.Error`, wrapped errors, `*exec.ExitError`, and plain
errors. In `git` and `gh`, assert the returned error is `*proc.Error` carrying stderr, nonzero status, and the
signaled bit; update existing error assertions. Add a failing-git/failing-gh contract test where a command must write
stderr and propagate exit status.

**Acceptance:** `go test ./internal/devtool/... ./cmd/devtool ./test/scripts` and `make check`; no package-local
`CommandError` remains.

## Slice 3 — one command registry in `cmd/devtool`

**Goal:** A command's name, help line, handler, and cancellation behavior come from one table.

**Contract:**

- Add `cmd/devtool/registry.go` with `type command struct` carrying the subcommand name, the exact root-help line,
  whether it is cancellation-aware, and a uniform handler
  `func(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int`.
- Derive root help, the missing-subcommand message and its comma-separated name list, and dispatch from the ordered
  registry. Replace `rootHelp`, `writeMissingSubcommand`, the two dispatch switches, and `cancellationAwareCommands`.
- Preserve the exact current root-help text, ordering, usage-error exit 2, unknown-subcommand message, and help exit
  0. `scripts/devtool.sh`'s `honors_cancellation` list stays static (it runs before the binary is built); extend
  `test/scripts/devtool_test.go` to assert it matches the registry's cancellation-aware entries, alongside the
  existing sync test.

**Tests:** `cmd/devtool/main_test.go` asserts every registry entry appears exactly once in root help and the missing
list, unknown/missing subcommand behavior, help paths, and cancellation exit statuses; the shell/Go parity test covers
the launcher list.

**Acceptance:** `go test ./cmd/devtool ./test/scripts -run 'TestRun|TestCommand|TestDevtool'` and `make check`.

## Slice 4 — normalized dependency seams

**Goal:** Command packages receive their dependencies and environment from the CLI wrapper; libraries do not read
process env or wall-clock time directly.

**Contract:**

- `checks` gets a `Deps` struct (`GH gh.Runner`, `Clock poll.Clock`, `Sleeper poll.Sleeper`) and
  `Wait(ctx, options, deps, stdout, stderr) int`; `DefaultDeps()` returns production seams. `enqueue` gets
  `Deps` (`GH gh.Runner`, `Gate prreview.GateEvaluator`, `GateDeps prreview.Deps`, `Sleeper poll.Sleeper`) and
  `Run(ctx, options, deps, stdout, stderr) int`; move `GateDeps` out of `Options` and drop the unused `Clock`
  parameter. `DefaultDeps()` for both never reads the environment.
- `coderabbit.DefaultDeps`/`withDefaults` do not read `DEVTOOL_REPO_ROOT`. The three CodeRabbit command wrappers set
  `deps.RepoRoot` from their `getenv("DEVTOOL_REPO_ROOT")` before calling the package; help text and behavior stay
  unchanged.
- `runRequestCoderabbitReview` formats its parse-error timestamp with the same clock as the package deps instead of
  `time.Now()`.
- Existing `cmd/devtool` package-level function seams and `workingDirectory`/`nowEpoch` remain as the CLI test seam;
  converting every command wrapper test to a shared struct is out of scope.

**Tests:** Update `checks`/`enqueue`/`coderabbit` tests to pass `Deps` explicitly; add a test that `DefaultDeps`
leaves `RepoRoot` empty while the command wrapper populates it from `getenv`; add a frozen-clock CLI test for the
sweep timestamp and usage-error timestamp.

**Acceptance:** `go test ./internal/devtool/checks ./internal/devtool/enqueue ./internal/devtool/coderabbit
./cmd/devtool ./test/scripts` and `make check`; no `os.Getenv` or `time.Now` in `internal/devtool` production code
except `poll.Real` and `proc`'s real clock.

## Slice 5 — port `cleanup-merged-branches.sh`

**Goal:** Move the merged-branch/worktree cleanup command to Go with one plan model, removing the 983-line bash script
and its `jq` dependency while preserving destructive safety behavior.

**Contract:**

- Command `devtool cleanup-merged-branches` keeps the script's flags (`-n/--dry-run`, `-f/--force`, `-y/--yes`,
  `--older-than`, `--stale`, `--fresh`, `--local-only`, `--remote-only`, `--exclude`, `--no-gh`, `--no-fetch`,
  `--color`, `--format text|json`, `-q/--quiet`, `--configure`, `-h/--help`), exact text and JSON output, and exit
  codes (0 success/configure, 1 runtime error, 2 usage error). Preserve all three eligibility passes (worktrees, local
  branches, origin branches), the ancestry/merged-PR/git-cherry merged proofs, config-worktree/branch protection,
  fresh/age/exclude rules, non-TTY `--yes` requirement, dry-run behavior, and "plan printed before non-TTY abort".
- Model the result as data: an eligibility/plan struct separating kept entries with reasons, planned removals, and
  remaining inventory, with pure text/JSON renderers. Destructive actions run only after confirmation and only over
  the computed plan; no interactive prompt or destructive call happens inside eligibility logic.
- Use `git.Runner` and `gh.Runner` throughout (no new package globals, no shelling out to jq). Keep worktree porcelain
  parsing local to `internal/devtool/cleanup`; do not create a shared worktree-helper package for a single caller.

**Implementation shape:**

- Create `internal/devtool/cleanup/` (`options`, plan/eligibility, renderers, runner with `proc`/`git`/`gh` seams;
  tests with fake runners and temp git fixtures in the existing integration style) and `cmd/devtool/cleanup_merged_branches.go`
  registered through the Slice 3 table.
- Convert `test/scripts/cleanup_merged_branches_test.go` from `RunScript` to `RunDevtool`; keep every existing protection,
  content-containment, detached, fresh, and gh-PR case, and add failing-git contract coverage and `--help` coverage.
  The shell script stays until all parity cases pass.
- Update `Makefile` (`cleanup-branches` runs `./scripts/devtool.sh cleanup-merged-branches $(ARGS)`; keep
  `cleanup-branches-test` through `RunDevtool`), `internal/devtool/changed/changed.go` target mapping and
  `test/scripts/changed_targets_test.go`, `.agents/skills/correctness-review/corpus.tsv` references only if the file's
  path is tracked there, `docs/recipes/bare-worktrees.md`, and the brain docs (`index/cmd.md`, `index/tooling.md`,
  `specs/ci/quality-gates.md`, `specs/ci/ci-pipeline.md`, `specs/testing/shell-script-harnesses.md`,
  `guides/branch-worktree-cleanup.md`).
- Delete `scripts/cleanup-merged-branches.sh` only after parity passes; add `changelog.d/<PR>.changed.md`.

**Acceptance:** `go test ./internal/devtool/cleanup ./test/scripts -run 'TestCleanupMergedBranches|TestChangedTargets'`,
`make cleanup-branches-test`, `make check`, and no tracked `scripts/cleanup-merged-branches.sh`.

## Non-goals

- Changing any devtool command's output, exit-code, or flag semantics, except the cleanup-moved implementation.
- Porting `with-run-lock.sh`, `hermetic-envelope.sh`, `surface-sweep.sh`, `check.sh`, or `ci/event-base.sh`.
- Re-splitting `prreview`/`coderabbit`/`enqueue` internals or rewriting every package to return result structs; keep the
  plan-data/renderer split as the pattern for new ports such as `cleanup`.
