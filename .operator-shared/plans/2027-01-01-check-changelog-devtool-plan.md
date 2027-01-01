---
description: 'TDD implementation plan for porting ci/check-changelog.sh to devtool check-changelog over internal/devtool/changelog with the shared classify exempt set.'
read_if: 'Executing the check-changelog devtool port: checker, CLI, CI/Makefile wiring, ci-guards consolidation, harness migration, changed targets, and docs.'
---

# Port `ci/check-changelog.sh` to `devtool check-changelog` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or
> superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Replace the bash changelog checker with `internal/devtool/changelog` + `devtool check-changelog`,
reusing `classify.IsInert` and preserving shape/presence/slug behavior.

**Architecture:** `internal/devtool/changelog` gains a filesystem checker (`Check`) using
`classify.IsInert` plus the `_test.go` exemption; `cmd/devtool/check_changelog.go` parses options and
resolves ROOT. CI/Makefile call the launcher; `devtool ci-guards` verifies the three-home exempt set and
the changelog presence-exemption line. The parity harness drives `RunDevtool`.

**Spec:** `.operator-shared/plans/2027-01-01-check-changelog-devtool.md`

## Global Constraints

- Exit statuses: 0 clean; 1 any violation or unreadable changed list; 2 usage or working-directory error.
- Shape: ignored names skipped; only top-level `held/` subdirectory; no subdirectory below `held/`;
  fragment names `^[0-9]+\.(added|changed|deprecated|docs|fixed)(-[0-9]+)?\.md$`; first line must not
  start `- `; report paths relative to `changelog.d/`.
- Presence only with `--changed-status`: Dependabot `dependabot[bot]`/`app/dependabot` bypasses
  presence but not shape; production path = not `classify.IsInert(path)` and not `*_test.go`; only a
  top-level non-ignored `.md` fragment with status `A` or `??` that exists in the tree counts.
- Slug with `--pr` and a changed list: skip statuses `M` and `T`; compare only top-level non-ignored
  fragments present in the tree that match the fragment name regex.
- Output: `changelog: ...` reports and `changelog: N violation(s) found` go to stdout; usage errors
  to stderr.
- Delete `ci/check-changelog.sh`; active docs and stale references must not point at it.

## Review Focus

- A changed-list line without a tab/status fails closed and a blank line is ignored; an unreadable
  changed file exits 1 instead of passing.
- A deleted (`D`) fragment satisfies neither presence nor slug, and a held or ignored fragment
  never counts for presence.
- An edited fragment (`M`/`T`) keeps its slug but does not satisfy presence; a status other than
  `M`/`T` is held to the PR slug.
- Dependabot bypass is presence-only; malformed or list-marked fragments still fail shape.
- `devtool ci-guards` still fails when the `*_test.go` exemption leaves the changelog check, or when
  `classify/rules.go`/mutation/codeql drift from the canonical set.

---

### Task 1: Add `classify.IsInert` and the changelog checker

**Files:**
- Modify: `internal/devtool/classify/classify.go`, `internal/devtool/classify/classify_test.go`
- Add: `internal/devtool/changelog/check.go`, `internal/devtool/changelog/check_test.go`

**Interfaces:**
- Produces: `classify.IsInert(path string) bool`.
- Produces: `changelog.Check(options CheckOptions, stdout, stderr io.Writer) int` with
  `CheckOptions{Root, ChangedFile, PullRequest, Author string}`.

- [ ] Add `TestIsInert` cases for every inert alternative, `*_test.go` remaining non-inert in
  `classify`, and non-matching paths; add `IsInert` over `inertPattern`.
- [ ] Add package tests for the checker covering every existing `TestChangelog` case (valid/ordinal/
  unknown/missing/wrong suffix/empty/absent/ignored/held/list-marker/subdirs/presence exemptions/
  dependency bot/status forms/edited/deleted/slug/status-less line), plus unreadable changed file
  and a presence helper line using `classify.IsInert` and `_test.go`.
- [ ] Implement `Check` and helpers (`presenceExempt(path) bool` returning
  `classify.IsInert(path) || strings.HasSuffix(path, "_test.go")`); run
  `go test ./internal/devtool/changelog ./internal/devtool/classify`; commit.

### Task 2: Add `devtool check-changelog`

**Files:**
- Add: `cmd/devtool/check_changelog.go`, `cmd/devtool/check_changelog_test.go`
- Modify: `cmd/devtool/registry.go`, `cmd/devtool/main_test.go`, `cmd/devtool/registry_test.go`

- [ ] Test help (`-h`/`--help`), unknown flag, missing flag value, extra positional, working-directory
  failure, root selection (arg > `DEVTOOL_REPO_ROOT` > cwd), flag mapping (`--changed-status`,
  `--pr`, `--author`), seam forwarding, streams, and status. Register `check-changelog` with
  `cancellationAware: false`, `cancelsChildrenOnSignal: false`; update root/registry expected lists.
- [ ] Implement the parser and registry entry; run CLI tests and lint; commit.

### Task 3: Wire CI/Makefile/ciguards, migrate harness, delete script

**Files:**
- Delete: `ci/check-changelog.sh`
- Modify: `Makefile`, `.github/workflows/ci.yml`, `internal/devtool/ciguards/{exempt.go,ciguards.go,workflows.go,check_flow_test.go,exempt_test.go}`, `internal/devtool/classify/rules.go` comment
- Replace: `test/scripts/changelog_test.go` (through `RunDevtool`), modify `test/scripts/changelog_presence_test.go`
- Modify: `internal/devtool/changed/{changed.go,changed_test.go}`, `test/scripts/changed_targets_test.go`

- [ ] Point `changelog-check` and `changelog-presence` at `./scripts/devtool.sh check-changelog`;
  make `changelog-checker-test` run `go test ./internal/devtool/changelog`; keep
  `changelog-check-test` on `test/scripts -run Changelog`.
- [ ] Add pinned `actions/setup-go` to the `changelog` job, run `./scripts/devtool.sh check-changelog .`
  for shape and the same launcher with flags for presence; update CI guard tokens and fixture ci.yml.
- [ ] Remove the check-changelog bash parser/clauses from `ciguards`; assert canonical across
  `rules.go`/mutation/codeql only; pin the changelog helper line containing `classify.IsInert(path)`
  and `strings.HasSuffix(path, "_test.go")`; update fixtures/mutation tests.
- [ ] Convert `TestChangelog` to `RunDevtool`, stop copying the deleted script in the presence
  fixture, and make the empty-selection failure test fail via a malformed fragment or fake devtool
  rather than a script stub; update changed-target mappings/tests (map package/command/harness
  paths; drop deleted script); run focused tests, `make shellcheck`, `make shell-portability`; commit.

### Task 4: Fold docs and verify

- [ ] Update `specs/ci/changelog-fragments.md`, `specs/ci/ci-pipeline.md` (three exempt homes,
  changelog setup-go/pure package test), `specs/ci/quality-gates.md`,
  `specs/testing/shell-script-harnesses.md`, `index/{cmd,internal,tooling}.md`, and stale active
  references (`guides/shell-portability.md`, `specs/release/darwin-cross-compile.md`).
- [ ] Fold durable clauses, delete this spec/plan and their catalog entry, add a changelog fragment.
- [ ] Run `make fmt`, `make brain-check`, `make check-docs`, focused package/CLI/harness tests and
  `make ci-guards-check`; full `make check` after the final stack rebase.
