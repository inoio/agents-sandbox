---
description: 'TDD implementation plan for porting scripts/coverage-patch.sh to devtool coverage-patch over internal/devtool/coveragepatch.'
read_if: 'Executing the coverage-patch devtool port: package move, orchestration seams, CLI, Makefile and harness migration, changed targets, and docs.'
---

# Port `scripts/coverage-patch.sh` to `devtool coverage-patch` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or
> superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Replace `scripts/coverage-patch.sh` and the standalone `coveragepatch` helper with
`internal/devtool/coveragepatch` + `devtool coverage-patch`, preserving patch-coverage behavior via the
in-process `basefetch` helper.

**Architecture:** `internal/devtool/coveragepatch` keeps the pure evaluator and adds `Run(ctx, runner,
invocationDir, options, stdout, stderr)` over `basefetch.Runner`. `cmd/devtool/coverage_patch.go` parses
the sequential flags and calls `Run`. The shell script and helper binary are deleted; Make targets, Go
harnesses, and changed-target mappings switch to the devtool command.

**Tech Stack:** Go stdlib, `internal/devtool/basefetch`, `internal/devtool/proc`, existing `RunDevtool`
and go-git/porcelain fixtures in `test/scripts`.

**Spec:** `.operator-shared/plans/2027-01-01-coverage-patch-devtool.md`

## Global Constraints

- Command: `devtool coverage-patch [--profile PATH] [--base REF] [--repo DIR] [--check-clean]
  [--resolve-base] [-h|--help]`.
- Preserve exact diagnostics: `coverage-patch: --profile requires a path`, `--base requires a ref`,
  `--repo requires a directory`, `unknown argument: <arg>`, `directory not found: <arg>`,
  `not a git repository: <resolved>`, `not a worktree: <resolved>`, `git status failed`,
  `uncommitted changes to Go files, .codecov.yml, or go.mod; commit them before checking patch coverage`,
  `cannot read coverage profile: <resolved>`, `git fetch <remote> <branch> failed (set
  COVERAGE_PATCH_SKIP_FETCH=1 to use local refs)`, `cannot resolve base ref: <normalized>`,
  `no merge-base between <normalized> and HEAD`, and `git diff-tree <normalized>...HEAD failed`.
- Exit statuses: 0 clean/`--check-clean`/`--resolve-base`, 1 uncovered added lines, 2 usage, repository,
  git, fetch, resolution, or input error.
- All Git subprocesses use `basefetch.Runner` (strips inherited Git location/pathspec variables); the
  status probe adds `GIT_OPTIONAL_LOCKS=0`, an empty temporary `core.hooksPath`, and
  `core.fsmonitor=false`.
- Registry entry `coverage-patch`: `cancellationAware: false`, `cancelsChildrenOnSignal: true`.
- Remove `scripts/coverage-patch.sh`, `internal/coveragepatch/cmd/coveragepatch`, and
  `COVERAGE_PATCH_HELPER`; package tests use injected runners, `test/scripts` drives the real binary via
  `RunDevtool`.

## Review Focus

- A dirty tree must fail before profile checks, base fetching, or compiling, even from a subdirectory or
  with inherited `GIT_DIR`/pathspec settings; optional locks, hooks, and fsmonitor must not run.
- Every base path must normalize/fetch identically to `basefetch.Resolve`, including skip-fetch, symbolic
  `origin/HEAD`, fully qualified tracking refs, and fetch/resolve diagnostics.
- `--resolve-base` must never read the profile; `--check-clean` must never read the profile or resolve base.
- Rename detection (`-M`), `--text`, `--unified=0`, and report output/source lines must stay unchanged.

---

### Task 1: Move the evaluator package and add orchestration

**Files:**
- Move: `internal/coveragepatch/{coveragepatch,diff,ignore,profile}.go` and tests to
  `internal/devtool/coveragepatch/`
- Delete: `internal/coveragepatch/cmd/coveragepatch/*`
- Create: `internal/devtool/coveragepatch/command.go`
- Create: `internal/devtool/coveragepatch/command_test.go` (replacing helper `run_test.go`)

**Interfaces:**
- Produces `type Options struct { Repo, Profile, Base string; CheckClean, ResolveBase, SkipFetch bool }`
- Produces `func Run(ctx context.Context, runner basefetch.Runner, invocationDir string, options Options,
  stdout, stderr io.Writer) int`
- Keeps `Evaluate`, `ParseAddedLines`, `ParseCodecovIgnore`, `ParseProfile`, and existing report helpers.

- [ ] **Step 1:** Move package files/tests; update `.codecov.yml` test relative path; delete helper cmd.
- [ ] **Step 2:** Add failing orchestration tests: repository/worktree resolution, status args/env and
  hook/optional-lock behavior via fake runner, clean/dirty/profile/resolve-base ordering, profile/config/
  module errors, resolve fetch/resolve/generic error mapping, merge-base/diff-tree failures and args,
  report/exit outcomes, temporary-dir failure. Keep existing evaluator tests passing.
- [ ] **Step 3:** Implement `command.go` with fake-runner-friendly helpers (`runGit`, path resolution,
  base error mapping, profile/config reads) and 100% package statement coverage.
- [ ] **Step 4:** Run `go test ./internal/devtool/coveragepatch -cover` and commit.

---

### Task 2: Add `devtool coverage-patch`

**Files:**
- Create: `cmd/devtool/coverage_patch.go`
- Create: `cmd/devtool/coverage_patch_test.go`
- Modify: `cmd/devtool/main.go`, `cmd/devtool/main_test.go`, `cmd/devtool/registry.go`,
  `cmd/devtool/registry_test.go`

**Interfaces:**
- Consumes `coveragepatch.Run`, `coveragepatch.Options`, `basefetch.DefaultRunner`.
- Produces help constant, `runCoveragePatch(ctx, args, stdout, stderr, getenv, getwd) int`, and registry
  entry `coverage-patch`.

- [ ] **Step 1:** Write CLI tests for help, missing option values, unknown arguments, working-directory
  failure, default/explicit options, `COVERAGE_PATCH_SKIP_FETCH=1` vs other values, runner forwarding, and
  update root-help/missing-subcommand/direct-help/cancellation/child-cancellation lists.
- [ ] **Step 2:** Implement sequential flag parsing and dispatch to the package seam.
- [ ] **Step 3:** Run `go test ./cmd/devtool -run CoveragePatch` and package coverage, then commit.

---

### Task 3: Migrate Make targets, harnesses, changed targets, and delete the script

**Files:**
- Delete: `scripts/coverage-patch.sh`
- Modify: `Makefile`, `test/scripts/coverage_patch_test.go`, `test/scripts/helpers_test.go`,
  `test/scripts/scoped_targets_test.go`, `test/scripts/changed_targets_test.go`
- Modify: `internal/devtool/changed/changed.go`, `internal/devtool/changed/changed_test.go`

**Steps:**
- [ ] Update Makefile targets to `./scripts/devtool.sh coverage-patch ...` and package test path.
- [ ] Convert `TestCoveragePatchScript` to `RunDevtool`; delete helper/fake-go cases; keep all fixture
  behavior cases (dirty probe, env/fsmonitor/hooks, diff drivers, base fetch/skip/symbolic/collision,
  resolve-base, rename, report, usage/errors); add a CLI-seam-covered case for missing worktree/profile if
  not already fixture-driven.
- [ ] Adapt `assertMakeTargetPassesBaseAsData` for the devtool coverage-patch target and update
  `scoped_targets_test.go` recipe expectations/fixtures to stub `scripts/devtool.sh coverage-patch`.
- [ ] Update changed-target mapping: remove `scripts/coverage-patch.sh`; map
  `internal/devtool/coveragepatch/*` and `cmd/devtool/coverage_patch{,_test}.go` to `coverage-patch-test`;
  add `coverage-patch-test` to generic `cmd/devtool/*.go` selection; update both changed-target test files.
- [ ] Run `make coverage-patch-test`, scoped/changed tests, and shellcheck/shell-portability; commit.

---

### Task 4: Fold docs and verify

- [ ] Update active docs listed in the spec; remove helper-seam descriptions and fold the command contract
  into `test-coverage.md` and harness state into `shell-script-harnesses.md`; update command/package indexes.
- [ ] Delete plan/spec and catalog entry; add changelog fragment after opening the PR.
- [ ] Run `make brain-check`, `make coverage-patch-test`, targeted CLI/package tests, and a complete
  `make check` once the stack is rebased on the final check-docs base; commit.
