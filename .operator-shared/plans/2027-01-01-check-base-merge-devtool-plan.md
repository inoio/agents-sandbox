---
description: 'TDD implementation plan for porting scripts/check-base-merge.sh to devtool check-base-merge over internal/devtool/basemerge.'
read_if: 'Executing the check-base-merge devtool port: basemerge orchestration, compile seam, cleanup semantics, CLI, harness migration, changed targets, and docs.'
---

# Port `scripts/check-base-merge.sh` to `devtool check-base-merge` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or
> superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Replace `scripts/check-base-merge.sh` with `internal/devtool/basemerge` + `devtool check-base-merge`,
preserving base resolution, trial merge, compile hook, diagnostics, and cleanup-failure behavior via in-process
`basefetch`.

**Architecture:** `internal/devtool/basemerge` exposes `Run(ctx, runner, repo, options, stdout, stderr)` and
owns the repository check, scratch/worktree lifecycle, basefetch resolution, merge-base/merge commands, compile
hook via a `proc.Run` seam, and cleanup. `cmd/devtool/check_base_merge.go` parses args/env and calls it.
`test/scripts/check_base_merge_test.go` drives the real binary through `RunDevtool`.

**Spec:** `.operator-shared/plans/2027-01-01-check-base-merge-devtool.md`

## Global Constraints

- CLI: `devtool check-base-merge [options] [BASE]`, BASE default `origin/main`; first arg `-h`/`--help` prints
  help exit 0; first arg starting `-` otherwise prints `check-base-merge: unknown option: <arg>` exit 2; more
  than one arg prints `check-base-merge: expected at most one base ref` exit 2.
- Env: `CHECK_BASE_MERGE_SKIP_FETCH=1` skips fetch; `CHECK_BASE_MERGE_COMPILE_CMD` overrides the compile command,
  default `make compile-all`.
- Runtime diagnostics/exit: not-a-repository, temp-dir, fetch/resolve, cannot-resolve-HEAD, no-merge-base,
  worktree-add, conflict/merge-failure, compile-failure, and cleanup-failure all exit 1; fresh/clean exit 0.
- Cleanup failure prints the worktree path plus `git -C <repo> worktree remove --force --force <worktree>`,
  preserves scratch, and changes exit 0 to 1 while preserving non-zero status.
- Registry `check-base-merge`: `cancellationAware: false`, `cancelsChildrenOnSignal: true`.
- Delete `scripts/check-base-merge.sh`; no shell-script test seam remains.

## Review Focus

- Fresh bases must print `fresh` and never create a worktree or run the compile hook; stale bases must compile
  the merged tree content.
- Every Git child strips inherited `GIT_DIR`/`GIT_WORK_TREE`/object/pathspec overrides while honoring
  repository-local config; fetch runs with hooks disabled and maintenance suppressed; the trial worktree merge
  ignores hooks/signing/maintenance config, and basic apply of `merge.ff=only` still merges.
- Conflict vs generic merge failure output and merge output indentation must stay stable; compile stdout/stderr
  must be forwarded, and compile failure must report its own diagnostic.
- Cleanup must always run and preserve the script's exit-status and scratch-preservation rules.

---

### Task 1: `basemerge` package and seam tests

**Files:**
- Create: `internal/devtool/basemerge/basemerge.go`
- Create: `internal/devtool/basemerge/basemerge_test.go`
- Create: `internal/devtool/basemerge/main_test.go`

**Interfaces:**
- `type Options struct { Base, CompileCommand string; SkipFetch bool }`
- `const DefaultCompileCommand = "make compile-all"`
- `func Run(ctx context.Context, runner basefetch.Runner, repo string, options Options, stdout, stderr io.Writer) int`
- package seam `var runCommand = proc.Run` for the `bash -c` compile child.

- [ ] Write fake-runner tests covering: repo check failure; temp-dir failure; base fetch/resolve/generic error
  mapping; HEAD failure; merge-base failure; fresh exit; worktree-add failure; merge success with exact args;
  conflict vs merge-failure with indented output and `ls-files -u` failure fallback; compile command default and
  override forwarding/status; cleanup success, cleanup failure on success/failure status, quoted retry output,
  and scratch preservation/removal. Keep 100% package statement coverage.
- [ ] Implement `basemerge.go` with small helpers (`checkRepository`, `mergeAndCompile`, `collectMergeFailure`,
  `runCompile`, `cleanup`, `shellQuote`) and verify `go test ./internal/devtool/basemerge -cover`.
- [ ] Commit.

---

### Task 2: `devtool check-base-merge` CLI

**Files:**
- Create: `cmd/devtool/check_base_merge.go`
- Create: `cmd/devtool/check_base_merge_test.go`
- Modify: `cmd/devtool/main.go` (or command file seam), `cmd/devtool/main_test.go`, `cmd/devtool/registry.go`,
  `cmd/devtool/registry_test.go`

- [ ] Test help/unknown/extra usage errors, getwd failure, default/explicit BASE, env compile command and skip
  fetch mapping, seams runner/options/status/writers, and registry/root-help/cancellation lists.
- [ ] Implement sequential parser + `basemerge.Run` dispatch and register the command.
- [ ] Run CLI/package tests and lint; commit.

---

### Task 3: Migrate Makefile, harness, changed targets, delete script

**Files:**
- Delete: `scripts/check-base-merge.sh`
- Modify: `Makefile`
- Modify: `test/scripts/check_base_merge_test.go`, `test/scripts/helpers_test.go`,
  `test/scripts/changed_targets_test.go`
- Modify: `internal/devtool/changed/changed.go`, `internal/devtool/changed/changed_test.go`

- [ ] Update Makefile target and `check-base-merge-test` (package + harness).
- [ ] Convert harness to `RunDevtool` (`--help`, usage, all real-git cases, cleanup failure, base resolution,
  compile hook, metachar base Make target case) and adapt `assertMakeTargetPassesBaseAsData` for the devtool
  target.
- [ ] Update changed-target mapping/tests and generic devtool expected lists; delete the script.
- [ ] Run `make check-base-merge-test`, changed/scoped tests, shellcheck/shell-portability; commit.

---

### Task 4: Fold docs and verify

- [ ] Update active docs and indexes; fold durable contract into `test-coverage.md` / `shell-script-harnesses.md`
  / `quality-gates.md`; delete plan/spec and catalog entry; add changelog after PR creation.
- [ ] Run `make brain-check`, focused tests, and full `make check` after final stack rebase; commit.
