---
description: 'TDD implementation plan for porting ci/check-deadcode.sh and ci/deadcodecheck to devtool check-deadcode over internal/devtool/deadcodecheck.'
read_if: 'Executing the check-deadcode devtool port: package move, analysis orchestration, CLI, harness migration, changed targets, and docs.'
---

# Port `ci/check-deadcode.sh` + `ci/deadcodecheck` to `devtool check-deadcode` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or
> superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Replace the bash dead-code gate and separate `ci/deadcodecheck` binary with
`internal/devtool/deadcodecheck` + `devtool check-deadcode`, preserving matrix/scoping/verdict
behavior through injected command seams instead of test-only env vars.

**Architecture:** `internal/devtool/deadcodecheck` keeps `ParseReport`, `ScanMarkers`, `Check`, and
`Diagnosis` and adds `Run(ctx, runner, repo, options, stdout, stderr) int` that runs the four
`go run deadcode@version -json` analyses (or one `TAGS` configuration), lists Go files with
`git ls-files '*.go'`, scans markers, and returns 0/1/2. `cmd/devtool/check_deadcode.go` maps
`DEADCODE_VERSION`, `PKG`, and presence-sensitive `TAGS` into options. The harness drives
`RunDevtool` in temp repos with fake `go`.

**Spec:** `.operator-shared/plans/2027-01-01-check-deadcode-devtool.md`

## Global Constraints

- Statuses: 0 clean; 1 diagnosis (unmarked finding, stale marker, unusable marker); 2 bad input or
  untrusted analysis (missing `DEADCODE_VERSION`, invalid args, failed analysis, malformed report,
  missing source file, git ls-files failure).
- Matrix: `microsandbox_ffi_path`, `integration microsandbox_ffi_path`, `msb microsandbox_ffi_path`,
  `integration msb microsandbox_ffi_path`; `TAGS` set selects one configuration (empty ->
  `no-tags`); configuration names replace spaces with `+`.
- `PKG` defaults `./...`; any other value prints `deadcode: PKG=<pkg> covers only part of the module;
  skipping the stale-marker pass` and disables stale-marker reporting.
- Child commands run with `basefetch.Environment({"CGO_ENABLED":"1"})`; no `go`, `git`, or env test
  seam remains in production.
- Registry `check-deadcode`: `cancellationAware: false`, `cancelsChildrenOnSignal: true`.
- Delete `ci/check-deadcode.sh` and `ci/deadcodecheck`.

## Review Focus

- Analysis stdout is parsed as the report; child stderr is forwarded; non-zero analysis, malformed
  payload, or missing source exits 2 instead of 0/1.
- Marker scanning drops `test/` paths before reading and before stale-marker checking, and marker
  `File` values match the module-relative paths from `git ls-files`.
- Multiple configurations merge findings and source names deterministically; a finding from one
  configuration still fails the gate.
- Scoped runs skip stale markers without suppressing unmarked findings; clean runs stay silent.
- Harness uses fake `go` plus a temp git repo so it stays offline and never invokes real deadcode.

---

### Task 1: Move and refactor `deadcodecheck` package with `Run`

**Files:**
- Move: `ci/deadcodecheck/main.go` → `internal/devtool/deadcodecheck/deadcodecheck.go`
- Move: `ci/deadcodecheck/deadcodecheck_test.go` → `internal/devtool/deadcodecheck/deadcodecheck_test.go`
- Move: `ci/deadcodecheck/main_test.go` → `internal/devtool/deadcodecheck/main_test.go`
- Add: `internal/devtool/deadcodecheck/command.go`, `command_test.go`

- [ ] Move package files; replace `main`/`run`/flag CLI with package `Run` and configuration/analysis/source helpers.
- [ ] Port pure tests and add fake-runner tests covering matrix and `TAGS` override, `CGO_ENABLED=1` env, go failure with forwarded stderr, malformed report, git ls-files failure, missing source file, clean/finding/stale/unusable output, scoped notice, test/ filtering, and all exit statuses. Keep 100% package statement coverage.
- [ ] Run `go test ./internal/devtool/deadcodecheck -cover` and package lint; commit.

---

### Task 2: Add `devtool check-deadcode` CLI

**Files:**
- Add: `cmd/devtool/check_deadcode.go`, `cmd/devtool/check_deadcode_test.go`
- Modify: `cmd/devtool/registry.go`, `cmd/devtool/main_test.go`, `cmd/devtool/registry_test.go`

- [ ] Test help, unknown argument, working-directory failure, missing/empty `DEADCODE_VERSION`, env mapping (PKG default, TAGS unset vs set empty/explicit), seams, status/writers, registry/root-help/cancellation lists.
- [ ] Implement parser and package dispatch; register the command with the prescribed metadata.
- [ ] Run CLI tests and lint; commit.

---

### Task 3: Migrate Makefile, harness, changed targets, delete old files

**Files:**
- Delete: `ci/check-deadcode.sh`, `ci/deadcodecheck/`
- Modify: `Makefile`
- Replace: `test/scripts/deadcode_test.go`
- Modify: `internal/devtool/changed/changed.go`, `changed_test.go`, `test/scripts/changed_targets_test.go`

- [ ] Point `make deadcode` at `./scripts/devtool.sh check-deadcode`; make `deadcode-test` run package tests plus the harness.
- [ ] Rewrite `TestDeadcode` over `RunDevtool` with go-git temp repos and a fake `go` emitting per-configuration reports; cover the old cases that survive (marked, unmarked, stale, malformed, missing source, single configuration, scoped, test/ finding/marker) plus analysis failure and env requirements.
- [ ] Update changed-target mappings/tests and generic devtool target lists; delete old script/package; run `make deadcode-test`, changed-target tests, shellcheck/shell-portability; commit.

---

### Task 4: Fold docs and verify

- [ ] Update active docs/indexes/catalog; remove old script/seam references; delete plan/spec/catalog entry; add changelog fragment after PR number is known.
- [ ] Run `make fmt`, `make brain-check`, `make check-docs`, focused tests/lint; full `make check` after final stack rebase.
