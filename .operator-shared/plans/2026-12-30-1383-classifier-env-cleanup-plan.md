---
description: 'TDD implementation plan for #1383 slice 7: remove obsolete DEVTOOL_REPO_ROOT classifier plumbing from PR-review and CodeRabbit commands after classify-changes moves in-process.'
read_if: 'Executing #1383 classifier env cleanup: prreview/coderabbit Deps, cmd/devtool env wiring and help texts, tests and docs.'
---

# Remove the classifier `DEVTOOL_REPO_ROOT` plumbing — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Delete repository-root plumbing that existed only to locate `ci/classify-changes.sh` from devtool PR-review and CodeRabbit commands. Keep `DEVTOOL_REPO_ROOT` for the launcher and `changed-targets` Makefile root.

**Architecture:** Mechanical removal from `prreview.Deps`, `coderabbit.Deps`, command wrappers/help, and tests; `ClassifyChanges` and the `Classifier` seam remain in-process from slice 6.

**Tech Stack:** Go, existing cmd/devtool and internal/devtool tests.

**Spec:** `.operator-shared/plans/2026-12-30-1383-classifier-env-cleanup.md`

## Global Constraints

- After this slice, `pr-review-state`, `pr-review-record`, `pr-review-resolve`, `pr-review-gate`, `coderabbit-allowance`, `request-coderabbit`, `request-coderabbit-review`, `wait-for-checks`, `wait-for-review`, `wait-for-greptile`, and `enqueue-pr` do not read `DEVTOOL_REPO_ROOT` and succeed when it is unset (other inputs/seams satisfied).
- `changed-targets` still resolves its Makefile root from `--make-root` then `DEVTOOL_REPO_ROOT`; launcher behavior and all unrelated commands unchanged.
- Keep `ClassifyChanges(ctx, deps, paths) (bool, error)` and the `Classifier` seam.
- Do not touch the base-SHA resolver (later ported to `devtool event-base`).

## Review Focus

- Remove `RepoRoot` from `prreview.Deps` and `coderabbit.Deps`, `DefaultDeps`, `withDefaults`, and `sweep.go` forwarding without breaking constructor literals or integration tests.
- Remove `deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")` only from the classifier-era command wrappers; leave changed-targets/launcher env lookup untouched.
- Remove only the classifier-related `DEVTOOL_REPO_ROOT  Checkout holding the trusted ci/classify-changes.sh ...` help lines while keeping unrelated environment entries.
- Update env-capture expectations in command tests and help snapshots; remove RepoRoot fields/assertions in package tests.

---

### Task 1: Remove package plumbing and update package tests

**Files:**
- Modify: `internal/devtool/prreview/classify.go`
- Modify: `internal/devtool/prreview/*_test.go`
- Modify: `internal/devtool/coderabbit/*.go`
- Modify: `internal/devtool/coderabbit/*_test.go`

**Interfaces:**
- Consumes: in-process classifier from slice 6.
- Produces: `prreview.Deps`/`coderabbit.Deps` without `RepoRoot`; `DefaultDeps`/`withDefaults` never read `DEVTOOL_REPO_ROOT`.

- [ ] **Step 1: Update package tests first**

Remove `RepoRoot` fields/assertions from prreview and coderabbit test literals, including `classify_test.go` env/root cases and constructor/default tests; add/retain assertions that default deps allocate without the env.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/prreview ./internal/devtool/coderabbit -v`
Expected: FAIL while `RepoRoot` fields/env reads still exist.

- [ ] **Step 3: Remove the fields and env reads**

Delete `RepoRoot` from both `Deps` structs and all defaults/forwarding; drop `os` imports where unused; leave `ClassifyChanges` returning `classify.Paths(paths).Code, nil`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/prreview ./internal/devtool/coderabbit -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/prreview internal/devtool/coderabbit
git commit -m "remove RepoRoot from classifier deps"
```

---

### Task 2: Remove command env wiring, help lines, and tests

**Files:**
- Modify: `cmd/devtool/pr_review_state.go`
- Modify: `cmd/devtool/pr_review_gate.go`
- Modify: `cmd/devtool/wait_for_review.go`
- Modify: `cmd/devtool/request_coderabbit_review.go`
- Modify: `cmd/devtool/enqueue_pr.go`
- Modify: `cmd/devtool/pr_review_state_test.go`
- Modify: `cmd/devtool/pr_review_gate_test.go`
- Modify: `cmd/devtool/wait_for_review_test.go`
- Modify: `cmd/devtool/enqueue_pr_test.go`
- Modify: `cmd/devtool/request_coderabbit_review_test.go`
- Modify: any shared test struct still compiling with removed `RepoRoot`
- Modify: `internal/devtool/changed/changed.go` / `test/scripts/changed_targets_test.go` only if imports/tests need updating (no mapping semantics change)

**Interfaces:**
- Consumes: package deps from Task 1.
- Produces: classifier-era wrappers no longer read `DEVTOOL_REPO_ROOT`; help texts omit classifier env line.

- [ ] **Step 1: Update command tests**

Remove env-capture expectations for `DEVTOOL_REPO_ROOT` (passed/empty) in the listed tests; update help snapshots; add a test proving each affected command succeeds without `DEVTOOL_REPO_ROOT` where seams allow. Keep changed-targets tests that exercise `DEVTOOL_REPO_ROOT` for the Makefile root.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/devtool -v`
Expected: FAIL on removed env/help expectations or stale RepoRoot references.

- [ ] **Step 3: Remove wiring and help lines**

Delete `deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")` assignments in the listed wrappers and remove classifier-specific `DEVTOOL_REPO_ROOT` help lines while preserving other env text. Remove unused `getenv` parameters only where the function no longer needs them (keep `runContext` switch signatures consistent).

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./cmd/devtool -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/devtool
git commit -m "remove classifier DEVTOOL_REPO_ROOT from command wrappers"
```

---

### Task 3: Update docs, changelog, and run acceptance

**Files:**
- Modify: `.operator-shared/index/cmd.md`
- Modify: `.operator-shared/index/tooling.md`
- Modify: `.operator-shared/specs/ci/quality-gates.md`
- Modify: `.operator-shared/specs/ci/review-gate.md`
- Modify: `.operator-shared/guides/ai-code-review.md`
- Modify: `.operator-shared/guides/github-workflow.md`
- Modify: `.operator-shared/specs/testing/shell-script-harnesses.md`
- Create: `changelog.d/1383.changed.md`

**Interfaces:**
- Consumes: green packages/CLI from Tasks 1–2.
- Produces: docs state PR-review/CodeRabbit commands classify in-process and no longer require `DEVTOOL_REPO_ROOT`, while launcher/changed-targets still do.

- [ ] **Step 1: Update docs and changelog**

Replace stale statements that classifier-using commands locate `ci/classify-changes.sh` under `DEVTOOL_REPO_ROOT`; retain the launcher/`changed-targets` contract. Add `changelog.d/1383.changed.md`.

- [ ] **Step 2: Run acceptance**

Run:
```bash
go test ./internal/devtool/prreview ./internal/devtool/coderabbit ./cmd/devtool ./test/scripts -run 'TestReviewGate|TestPrReview|TestCoderabbit|TestRequestCoderabbit|TestWaitForReview|TestEnqueuePr|TestChangedTargets' -count=1
make check
```
Verify grep shows no classifier `RepoRoot`/`DEVTOOL_REPO_ROOT` in `internal/devtool/prreview`, `internal/devtool/coderabbit`, or classifier-era `cmd/devtool/*_*.go` help text (keep changed-targets/launcher references).

- [ ] **Step 3: Commit**

```bash
git add -A
git commit -m "remove classifier DEVTOOL_REPO_ROOT plumbing"
```
