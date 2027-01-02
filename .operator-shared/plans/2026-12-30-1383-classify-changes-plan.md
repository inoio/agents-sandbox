---
description: 'TDD implementation plan for #1383 slice 6: move ci/classify-changes.sh into internal/devtool/classify and devtool classify-changes, update workflows and CI guards.'
read_if: 'Executing #1383 classify-changes: rules constants, classify package, prreview in-process classification, workflows, ci/check-ci-guards.sh, parity tests.'
---

# Port `ci/classify-changes.sh` to `devtool classify-changes` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make change classification a Go package with one source of truth, expose `devtool classify-changes`, remove devtool's last shell-out dependency, and move `changes`/`msb-pr` workflows and CI guards to devtool.

**Architecture:** `internal/devtool/classify/rules.go` holds the literal patterns the CI guard reads; `classify.go` compiles them and classifies path slices. `cmd/devtool/classify_changes.go` reads the list and prints the three lines; `prreview.ClassifyChanges` calls the package in-process. Workflows invoke `./scripts/devtool.sh classify-changes`.

**Tech Stack:** Go stdlib (`os`, `regexp`, `strings`, `fmt`), `internal/devtool/prreview`, workflow YAML, bash guard script, existing `test/scripts` `RunDevtool` harness.

**Spec:** `.operator-shared/plans/2026-12-30-1383-classify-changes.md`

## Global Constraints

- Command: `devtool classify-changes <changed-files-list>`.
- Exactly one readable path; wrong arity prints `classify-changes: usage: devtool classify-changes <changed-files-list>` to stderr exit 2. Missing/unreadable path prints `classify-changes: cannot read changed-files list: <path>` stderr exit 1 with no `code=` stdout.
- Read the whole file without scanner limits; shell/grep line semantics: empty file has zero lines, one trailing newline terminates the last line without an empty path, an interior blank line is a real non-inert line.
- Output exactly `code=<true|false>\nexec=<true|false>\nharness=<true|false>\n`.
- Patterns exactly:
  - inert: `^(docs/|\.operator-shared/|Formula/|\.github/ISSUE_TEMPLATE/|\.agents-sandbox/|\.idea/|internal/testutil/)|\.md$|^\.gitignore$|^\.coderabbit\.yaml$`; `code=false` iff every path is inert.
  - exec: `code=true` or any path matches `^docs/`; the derivation in `classify.go` must contain the exact line `if code || docsPattern.MatchString(path) {`.
  - harness: `^(cmd/agents-sandbox/|internal/agent/|internal/runoptions/|internal/termio/|internal/configpaths/|internal/git/|internal/hostlock/|internal/sysinfo/|internal/sandbox/(analyser/|channel/|detached/|docker/|image/|learn/|learnapply/|msb/|naming/|options/|prepare/|pressure/|readback/|reprovision/|runtime/|session/|transfer/|vm/)|test/msb/|scripts/with-run-lock\.sh$|Makefile$|\.github/workflows/msb)|^go\.(mod|sum)$`.
- `internal/devtool/classify/rules.go` exposes raw-string constants `InertPattern`, `DocsPattern`, `HarnessPattern`.
- Do not add `classify-changes` to `cancellationAwareCommands`. The base resolver was later ported separately to `devtool event-base`.
- Slice is atomic: package, CLI, prreview in-process switch, workflows, guards, fixtures land together. Keep `Classifier` seam and `RepoRoot` plumbing for slice 7.

## Review Focus

- Line splitting edge cases: empty content, `a\n`, `a\n\nb\n`, interior blank line, CRLF treated as path with `\r` like grep (not stripped), final line without newline, >64 KiB lists.
- Pattern fidelity: structured literals exactly match the current regexes; harness path positives/exclusions; docs-only yields code=false exec=true harness=false; all inert sets.
- CLI reads whole file with `os.ReadFile` (no scanner); error ordering; no stdout on error.
- `prreview.ClassifyChanges` returns `classify.Paths(paths).Code, nil`; remove temp-file/proc seams and update gate/coderabbit tests that asserted script-missing/`DEVTOOL_REPO_ROOT` failures to assert in-process behavior; keep `Classifier` seam and `Deps.RepoRoot` (cleanup slice follows).
- Workflows: add pinned `actions/setup-go` (`go-version-file: .go-version`, `cache: true`, same SHA) before classify in ci.yml `changes` and msb-pr.yml `harness` jobs; replace script calls with `./scripts/devtool.sh classify-changes /tmp/changed.txt`; keep extraction/fail-closed/tag logic and `changes` pipe-free.
- Guards: read rules.go raw literal, keep canonical exempt-set comparison, pin `DocsPattern` and exact exec line, workflow token checks, setup-go presence, keep general shell/workflow pipe checks; fixtures/mutations cover each.

---

### Task 1: Classifier package

**Files:**
- Create: `internal/devtool/classify/rules.go`
- Create: `internal/devtool/classify/classify.go`
- Create: `internal/devtool/classify/classify_test.go`
- Create: `internal/devtool/classify/main_test.go` (fail-fast mocks required by the test-package contract test)

**Interfaces:**
- Consumes: stdlib.
- Produces:
  - `const InertPattern`, `DocsPattern`, `HarnessPattern` in `rules.go` as raw-string literals.
  - `type Result struct { Code, Exec, Harness bool }`
  - `func Paths(paths []string) Result`
  - `func Lines(content string) []string`

- [ ] **Step 1: Write failing package tests**

Table tests for `Lines` (empty, trailing newline, interior blank, no final newline, large list), `Paths` for every inert alternative, docs-only (`code=false exec=true`), mixed code+docs, all harness positives and narrowed/excluded `internal/sandbox` paths (`state/`, `volume/`), non-code non-harness, and result/output ordering. Test compiled regexes compile and patterns match literal edge cases.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/classify -v`
Expected: FAIL because package files are absent.

- [ ] **Step 3: Implement rules and classification**

Put exact raw literals in `rules.go`. Compile regexes once in `classify.go`; `Lines` implements shell line semantics without `bufio.Scanner`; `Paths` starts `code=true` only if non-inert paths exist (empty => false), derives exec with the exact required line, computes harness with regex. Add `main_test.go` installing fail-fast mocks.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/classify -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/classify
git commit -m "add classify package as source of truth"
```

---

### Task 2: `devtool classify-changes` command and register it

**Files:**
- Create: `cmd/devtool/classify_changes.go`
- Create: `cmd/devtool/classify_changes_test.go`
- Modify: `cmd/devtool/main.go`
- Modify: `cmd/devtool/main_test.go`

**Interfaces:**
- Consumes: `classify.Lines`, `classify.Paths`.
- Produces: `const classifyChangesHelp string`, `func runClassifyChanges(args []string, stdout, stderr io.Writer) int`.

- [ ] **Step 1: Write CLI unit tests**

Tests for wrong arity usage/exit 2, missing/unreadable path diagnostic exit 1 no stdout, help exit 0, exact three-line output for sample files, large file handling via temp file. Update main_test root help/missing-subcommand and non-cancellation cases.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/devtool -run 'ClassifyChanges|TestRunNoArgs|TestCommandHonorsCancellation' -v`
Expected: FAIL because command unregistered.

- [ ] **Step 3: Implement and register**

Read file via `os.ReadFile`; on write/read error print exact diagnostic and return 1; call `classify.Paths(classify.Lines(string(data)))`; print booleans with `fmt.Fprintf`. Register `classify-changes` in root help, missing-subcommand list, switch; not cancellation-aware.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/classify ./cmd/devtool -run 'Classify|TestRunNoArgs|TestCommandHonorsCancellation|TestHelp' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/devtool/classify_changes.go cmd/devtool/classify_changes_test.go cmd/devtool/main.go cmd/devtool/main_test.go
git commit -m "add devtool classify-changes command"
```

---

### Task 3: Switch prreview classification in-process

**Files:**
- Modify: `internal/devtool/prreview/classify.go`
- Modify: `internal/devtool/prreview/classify_test.go`
- Modify: `internal/devtool/prreview/gate_test.go` (and any other prreview/coderabbit tests affected by default classifier behavior)

**Interfaces:**
- Consumes: `classify.Paths`.
- Produces: `ClassifyChanges(ctx, deps, paths) (bool, error)` returning `classify.Paths(paths).Code, nil`; keep `Classifier` type/seam and `Deps.RepoRoot` field for slice 7.

- [ ] **Step 1: Rewrite classification tests**

Replace shell-script fixtures/temp seams in `classify_test.go` with package behavior tests for docs/code/harness/inert inputs; remove tests for missing temp/seams and script output errors. Update gate tests that expected missing classifier/`DEVTOOL_REPO_ROOT` to expect in-process classification; adjust any coderabbit test expecting classifier errors via default deps.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/prreview ./internal/devtool/coderabbit -run 'TestClassify|TestReviewGate|TestCoderabbit|TestRequestCoderabbit' -v`
Expected: FAIL for old shell-based expectations.

- [ ] **Step 3: Implement in-process classification**

Reduce `ClassifyChanges` to `return classify.Paths(paths).Code, nil`; delete temp-file, proc, os/filepath/strings imports and helper seams. Keep `Classifier` and `Deps` fields as specified.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/prreview ./internal/devtool/coderabbit -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/prreview internal/devtool/coderabbit
git commit -m "classify PR changes in-process"
```

---

### Task 4: Move workflows and CI guards to the Go classifier

**Files:**
- Delete: `ci/classify-changes.sh`
- Modify: `.github/workflows/ci.yml`
- Modify: `.github/workflows/msb-pr.yml`
- Modify: `ci/check-ci-guards.sh`
- Modify: `test/scripts/ci_guards_test.go`

**Interfaces:**
- Consumes: `internal/devtool/classify/rules.go` constants and `classify.go` exact exec line.
- Produces: workflows call `./scripts/devtool.sh classify-changes` after pinned setup-go; guard reads Go source of truth.

- [ ] **Step 1: Update guard script and fixture tests**

Change `ci/check-ci-guards.sh`: `CLASSIFY_RULES`/`CLASSIFY_GO` paths; parse `InertPattern` raw literal from `rules.go` (same alternation decoding and canonical `assert_canonical`), assert `DocsPattern` `^docs/` and exact `if code || docsPattern.MatchString(path) {` line; change workflow token checks to `./scripts/devtool.sh classify-changes`; require `actions/setup-go` in `ci.yml changes` and `msb-pr.yml harness`; remove shell-classifier early-exit-pipe source checks while keeping changes pipe-free and general shell pipe checks. Update `test/scripts/ci_guards_test.go` fixture writer to create both Go files with canonical content and rewrite mutations for InertPattern/DocsPattern/exec-line/workflow call path/missing setup-go.

- [ ] **Step 2: Update workflows and delete script**

In ci.yml `changes`, add setup-go before classify and replace script call with devtool launcher; keep fail-closed/tag/pipe-free behavior. In msb-pr.yml `harness`, add setup-go and replace pipeline source with devtool launcher, keeping `harness=` extraction. Delete `ci/classify-changes.sh`.

- [ ] **Step 3: Run guard and workflow checks**

Run: `make ci-guards-check`, `make ci-guards-check-test`, `make actionlint`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add -A
git commit -m "move change classification workflows to devtool"
```

---

### Task 5: Convert parity tests, wiring, docs, changelog

**Files:**
- Modify: `test/scripts/classify_changes_test.go`
- Modify: `internal/devtool/changed/changed.go`
- Modify: `test/scripts/changed_targets_test.go`
- Modify: docs: `.operator-shared/specs/ci/ci-pipeline.md`, `.operator-shared/specs/ci/quality-gates.md`, `.operator-shared/specs/ci/review-gate.md`, `.operator-shared/specs/ci/hosted-msb-workflows.md`, `.operator-shared/index/cmd.md`, `.operator-shared/index/tooling.md`, `.operator-shared/specs/testing/shell-script-harnesses.md`
- Create: `changelog.d/1383.changed.md`

**Interfaces:**
- Consumes: green package/CLI/workflows/guards from prior tasks.
- Produces: parity through `RunDevtool`, target mapping to new package/command/harness, docs noting the base resolver was still bash at that point (later ported to `devtool event-base`).

- [ ] **Step 1: Convert parity tests**

Replace `RunScript`/`classifyChangesScript` with `RunDevtool(t, tb.TempDir(), nil, "classify-changes", listPath)`; keep >64 KiB, docs/inert/harness/process/exclusion fixtures; add missing-file, wrong-arity and help cases. Remove stale script-path helper.

- [ ] **Step 2: Update target mapping and docs**

In `changed.go`, remove `ci/classify-changes.sh` entry; map `internal/devtool/classify/*` to `classify-changes-test` and `ci-guards-check` plus generic Go targets; map `cmd/devtool/classify_changes.go`/test and harness test appropriately; keep `ci/classify-changes.sh` references removed. Update `changed_targets_test.go` cases. Update docs listed to devtool command (the base resolver later moved to `devtool event-base`). Add `changelog.d/1383.changed.md`.

- [ ] **Step 3: Run final acceptance**

Run:
```bash
go test ./internal/devtool/classify ./internal/devtool/prreview ./internal/devtool/coderabbit ./test/scripts -run 'TestClassify|TestReviewGate|TestCIGuards|TestChangedTargets' -count=1
make classify-changes-test
make ci-guards-check
make ci-guards-check-test
make actionlint
make check
```
Expected: all PASS; `git ls-files ci/classify-changes.sh` empty.

- [ ] **Step 4: Commit**

```bash
git add -A
git commit -m "port classify-changes to devtool and remove shell classifier"
```
