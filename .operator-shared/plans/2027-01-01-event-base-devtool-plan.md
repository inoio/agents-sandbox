---
description: 'TDD implementation plan for porting ci/event-base.sh to devtool event-base over internal/devtool/eventbase with a shared basefetch --no-tags fetch.'
read_if: 'Executing the event-base devtool port: eventbase package, CLI, basefetch --no-tags, workflow/ci-guards wiring, harness migration, changed targets, and docs.'
---

# Port `ci/event-base.sh` to `devtool event-base` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or
> superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Replace the bash base-SHA resolver with `internal/devtool/eventbase` + `devtool event-base`,
sharing `basefetch.Fetch` (with `--no-tags`) and preserving event behavior while adopting devtool
git-failure propagation.

**Architecture:** `internal/devtool/eventbase.Run` maps an explicit `Options` value over a
`basefetch.Runner`: push checks `cat-file`, pull_request calls `basefetch.Fetch` then `merge-base`,
merge_group prints its base SHA. `cmd/devtool/event_base.go` maps the six GitHub env vars and
working directory. CI and `msb-pr` call the launcher; `ci-guards` pins the token and fail-closed
shape. Harness drives `RunDevtool`.

**Spec:** `.operator-shared/plans/2027-01-01-event-base-devtool.md`

## Global Constraints

- Valid printed values: push `GITHUB_BEFORE` commit, pull-request merge-base SHA, merge-group
  `GITHUB_MERGE_GROUP_BASE_SHA`; stdout is the SHA plus newline, success exits 0.
- Input-decided undecidable cases print the existing `event-base: ...` diagnostic and exit 1; no
  `HEAD^` fallback. Pull-request base prefers `GH_PR_BASE_REF` over `GITHUB_BASE_REF`.
- Pull-request fetch uses `basefetch.Fetch` with `--no-tags`; fetch/merge-base git failures forward
  captured stderr, keep the `event-base:` diagnostic, and return `proc.ExitStatus` of the git error.
- CLI usage or working-directory errors exit 2; package code reads no environment.
- Registry `event-base`: `cancellationAware: false`, `cancelsChildrenOnSignal: true`.
- Delete `ci/event-base.sh`; all workflow and doc references move to `./scripts/devtool.sh event-base`.

## Review Focus

- A missing or unsupported event, empty `before`, zero/unresolvable commit, missing base/SHA, or
  empty merge-group SHA fails exit 1 with no stdout.
- `GH_PR_BASE_REF` wins when set; otherwise `GITHUB_BASE_REF`; both empty fails before any fetch.
- Fetch and merge-base failures forward git stderr and exit with the git status, while a successful
  fetch/merge-base prints only the SHA.
- `--no-tags` is on the shared `basefetch.Fetch` call and its callers' expected arguments tests.
- `ci-guards` still rejects an inlined merge-base, a `||`/pipe fallback, and missing setup-go in the
  `changelog` job while pinning the new launcher token in `ci.yml` and `msb-pr.yml`.

---

### Task 1: Add `--no-tags` to `basefetch.Fetch`

**Files:**
- Modify: `internal/devtool/basefetch/basefetch.go`, `internal/devtool/basefetch/basefetch_test.go`
- Modify any caller tests asserting the fetch argv (`coveragepatch`, `basemerge` if present)

- [ ] Update the expected fetch arg lists to include `--no-tags` after `--quiet`; add the flag to
  `basefetch.Fetch`; run `go test ./internal/devtool/basefetch ./internal/devtool/coveragepatch ./internal/devtool/basemerge`; commit.

### Task 2: Add `internal/devtool/eventbase`

**Files:**
- Add: `internal/devtool/eventbase/eventbase.go`, `internal/devtool/eventbase/eventbase_test.go`

**Interfaces:**
- Consumes: `basefetch.Runner`, `basefetch.Fetch`, `proc.Stderr`, `proc.ExitStatus`.
- Produces: `eventbase.Options{Event, SHA, BaseRef, PullRequestBaseRef, Before, MergeGroupBaseSHA string}` and
  `eventbase.Run(ctx context.Context, runner basefetch.Runner, repo string, options Options, stdout, stderr io.Writer) int`.

- [ ] Add fake-runner tests for every event: push valid/zero-absent/unresolvable `before`; schedule
  and workflow_dispatch unsupported; merge_group valid/missing; pull_request merge base,
  `GH_PR_BASE_REF` preference and fallback, missing base/SHA; fetch failure forwarding stderr plus
  diagnostic and propagating status (e.g. 128); merge-base failure with/without stderr forwarding
  and propagating status; no `HEAD^` or extra git calls. Assert the fetch runs through
  `basefetch.Fetch`/`--no-tags`.
- [ ] Implement `Run` and helpers; run `go test ./internal/devtool/eventbase -cover`; commit.

### Task 3: Add `devtool event-base`

**Files:**
- Add: `cmd/devtool/event_base.go`, `cmd/devtool/event_base_test.go`
- Modify: `cmd/devtool/registry.go`, `cmd/devtool/main_test.go`, `cmd/devtool/registry_test.go`

- [ ] Test help, unexpected args, working-directory failure, all six env mappings, seam forwarding,
  stdout/stderr/status, registry/root-help/cancellation lists; register with the prescribed
  metadata.
- [ ] Implement parser and dispatch; run CLI tests and lint; commit.

### Task 4: Wire workflows/Makefile/ciguards, migrate harness, delete script

**Files:**
- Delete: `ci/event-base.sh`
- Modify: `Makefile`, `.github/workflows/ci.yml`, `.github/workflows/msb-pr.yml`,
  `internal/devtool/ciguards/{workflows.go,ciguards.go,check_flow_test.go}`
- Replace/modify: `test/scripts/event_base_test.go`
- Modify: `internal/devtool/changed/{changed.go,changed_test.go}`, `test/scripts/changed_targets_test.go`

- [ ] Point `event-base-test` at `go test ./internal/devtool/eventbase` plus `test/scripts -run EventBase`;
  replace every `ci/event-base.sh` call in `ci.yml` (`changes`, `changelog`) and `msb-pr.yml`
  (`harness`) with `./scripts/devtool.sh event-base`.
- [ ] Update `ciguards`: require `./scripts/devtool.sh event-base` in both ci.yml jobs and the
  msb-pr harness, update base-pipe/fallback regexes and error messages, and update fixture
  ci.yml/msb-pr plus mutation tests (still rejecting inlined merge-base, `||`, and pipes).
- [ ] Convert `runEventBase` to `RunDevtool`; replace the offline pull-request cases with RunDevtool
  and add a real failing fetch/base case asserting diagnostic/stderr/status; update changed-target
  mappings/tests (drop deleted script; map eventbase package, command, harness, and basefetch
  consumer); run focused tests, `make shellcheck`, `make shell-portability`; commit.

### Task 5: Fold docs and verify

- [ ] Update `specs/ci/ci-pipeline.md`, `specs/ci/quality-gates.md`,
  `specs/testing/shell-script-harnesses.md`, `index/{cmd,internal,tooling}.md`, and stale active
  references; fold durable clauses, delete this spec/plan and their catalog entry, add a changelog
  fragment.
- [ ] Run `make fmt`, `make brain-check`, `make check-docs`, focused package/CLI/harness tests,
  `make event-base-test`, and `make ci-guards-check`; full `make check` after the final stack rebase.
