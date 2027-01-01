---
description: 'CI-capacity subspec 1: post-merge trigger trims (drop duplicate main-push checks, CodeQL/fuzz push triggers) and a dedicated nightly workflow with per-job failure issues.'
read_if: 'Implementing CI trigger cleanup, nightly.yml extraction, dropping push-main lint/test/race/deadcode/CodeQL/fuzz runs, or per-job scheduled-failure issues.'
---

# CI capacity: post-merge triggers and nightly

Subspec 1 of the CI runner-capacity split. Siblings: [PR gating and cache](2027-01-01-ci-capacity-pr-cache.md),
[merge queue](2027-01-01-ci-capacity-merge-queue.md), [msb shards](2027-01-01-ci-capacity-msb-shards.md).

## Constraint and facts

`inoio` is on GitHub Free: 20 concurrent GitHub-hosted jobs for the whole organization. A measured window
(2027-01-01, 200 runs / 100 min) hit 20 concurrent jobs with 40 queued runs / 90 queued jobs and waits up to ~45m.

- Every sampled `push main` CI run had the same `head_sha` as a successful `ci` `merge_group` run on that SHA
  (0 unmatched of the last 11 merges): the queue commit is what lands.
- `push release/*` gets the same treatment once the release-branch merge queue lands (merge-queue subspec).
- A required check skipped by its `if` reports success.

## Target triggers

Post-merge `push main`:

- Keep `changes` (gates the writer by `code` and `image`) and `integration-cache-writer` when the changeset is
  image-affecting (the writer is cache maintenance; its narrowing is in the PR/cache subspec).
- Drop `lint`, `test`, `race`, `deadcode` (same SHA already passed `merge_group`), `hermetic` (PR gate),
  `vulncheck` (nightly/tag), `CodeQL` (PR + weekly), `fuzz` (nightly).
- Tags keep today's full validation chain and release gate.

Nightly:

- New `.github/workflows/nightly.yml` (name `nightly`, schedule) carrying `integration-fresh`, `integration-podman`,
  `reviewed-releases`, `vulncheck`. This removes `lint`/`test`/`race`/`deadcode`/`hermetic`/`changes` from
  `ci.yml`'s schedule; `changes`' schedule classification can go too because nothing on the schedule consumes its
  outputs.
- Unchanged nightly workflows: `msb` (smoke + journeys shards), `fuzz` (discover + 12 targets × 15m),
  `backport-audit`.
- `fuzz.yml` drops `push: main`; keeps `schedule` and `workflow_dispatch`.
- `codeql.yml` keeps `pull_request` and `schedule` (weekly Monday) and `workflow_dispatch`; drops `push: main`; the
  `ruby` matrix entry runs only on schedule/dispatch (it scans only the Jekyll `Gemfile`, and `docs/**` is in
  `paths-ignore`).

## Nightly failure issues (per job)

- `nightly` joins `.github/workflows/scheduled-failure.yml`'s
  `workflow_run.workflows: [ci, msb, CodeQL, fuzz, backport-audit, nightly]`;
  `TestScheduledFailureCoversEveryScheduledWorkflow` enforces the list matches every workflow with `schedule:`.
- `ci/report-scheduled-failure.sh` moves from one `[Scheduled failure] <workflow>` issue to one issue **per failed
  job**: title `[Scheduled failure] <workflow>: <job name>`, matched by exact title plus the `github-actions` author.
  For each failed/timed-out job it opens or comments on that job's issue with the run link/attempt, commit, and the
  job link. A failure with no job-level entry (e.g. `startup_failure` or an unreadable job list) falls back to the
  workflow-level `[Scheduled failure] <workflow>` issue so an error never reports silently. The listener's
  per-workflow concurrency group still serializes creates, so two runs cannot open duplicates.
- Resulting issues: `[Scheduled failure] nightly: vulncheck`,
  `[Scheduled failure] nightly: integration (docker build, fresh)`,
  `[Scheduled failure] nightly: integration (podman build)`,
  `[Scheduled failure] nightly: reviewed releases`; msb, fuzz (`fuzz (...)` per target), CodeQL
  (`analyze (go)` etc.) and backport-audit get per-job issues through the same script.
- Nightly jobs must not set `continue-on-error: true`; a failed job only fires an issue when its failure fails the
  run.
- Issues never auto-close on a later green run; closing stays manual. Existing workflow-level issues stay until
  closed manually; new failures use per-job titles.

## Implementation touchpoints

- `.github/workflows/ci.yml`: drop schedule triggers/jobs from the Go and validation jobs; drop post-merge
  `lint`/`test`/`race`/`deadcode`/`hermetic`/`vulncheck` trigger arms from the `push main` path.
- New `.github/workflows/nightly.yml`; `.github/workflows/scheduled-failure.yml`; `ci/report-scheduled-failure.sh`;
  `test/scripts/scheduled_failure_test.go`.
- `.github/workflows/fuzz.yml` and `.github/workflows/codeql.yml` trigger/matrix edits; `ci/check-ci-guards.sh`
  and `test/scripts/ci_guards_test.go` for trigger and schedule assertions.
- Specs: `.operator-shared/specs/ci/ci-pipeline.md`, `auxiliary-workflows.md`, `quality-gates.md` where schedule
  cadence is documented; index/catalog for the new workflow.

## Verification

- `make check-docs` (catalog coverage, scheduled-failure test), `make test PKGS='./test/scripts/...'` and
  `ci/check-ci-guards.sh` fixtures; no workflow change lands without the guard fixtures updated.
