---
description: 'CI-capacity subspec 3: label preflight semantics, moving the integration build to the merge queue, unifying release branches onto the queue, and raising the queue timeout.'
read_if: 'Implementing merge-queue integration builds, label preflight for run-integration/run-msb-journeys, release-branch merge queue parity, or CI ruleset timeout/required-check changes.'
---

# CI capacity: merge queue and release branches

Subspec 3 of the CI runner-capacity split. Siblings: [triggers and nightly](2027-01-01-ci-capacity-triggers-nightly.md),
[PR gating and cache](2027-01-01-ci-capacity-pr-cache.md), [msb shards](2027-01-01-ci-capacity-msb-shards.md).

## Constraint and facts

GitHub Free caps the org at 20 concurrent hosted jobs. The merge queue builds the landed batch SHA; a required check
skipped by its `if` reports success, so a stage can skip on PR and run on the queue without changing the required
context list. `check_response_timeout_minutes` accepts 1–360. Modeled queue work with four journeys shards is ~7m
of job time; the 60m timeout was too tight against observed global waits up to ~45m.

## Labels and re-running

- Labels are persistent (current `run-integration-podman` behavior): `run-integration` / `run-msb-journeys` /
  `run-integration-podman` run when applied and on every subsequent ready-PR `synchronize` while present. After a
  queue failure, label once and push fixes; remove the label once the queue passes.
- Re-run without a new commit: GitHub's "Re-run failed jobs" on the existing run re-executes the job. For a fresh
  workflow run on the same SHA, remove and re-add the label (`labeled` fires again). Event-only label semantics
  were rejected: a fixed push would silently skip preflight until the label was toggled.
- Label-triggered jobs may run on a draft when the label is applied.
- `run-msb-journeys` matrix wiring lives in the [msb-shards subspec](2027-01-01-ci-capacity-msb-shards.md).

## Integration build on the merge queue

- `integration (docker build)` reader is label-only on the ready PR (`run-integration`; skipped reports success) and
  runs for real on `merge_group`; it drops from every per-push PR path. It stays the reader on tags (uncached) and
  manual dispatch.
- `integration-cache-writer` stays the single `main` writer, now gated on the classifier's `image` output (see the
  PR/cache subspec).
- A queue failure is inspectable from the merge-group run and the PR; the `run-integration` label pre-flights it on
  the PR head before re-enqueueing.
- Jobs run in parallel on the queue, so integration's ~13m build sits under the journeys shard critical path rather
  than adding to it.

## Release-branch parity

- `protect release branches` gains the same `merge_queue` rule as `protect main` (`MERGE` method, `ALLGREEN`
  grouping, up to 5 entries, no bypass actors) and the same required contexts (seven branch checks plus the five
  `msb` contexts configured in the msb-shards subspec). No bypass actors.
- Post-merge `push: release/*` CI branches are removed: the queue already validated the landed SHA, the cache writer
  is `main`-only (release branches stay import-only), and tags validate the release chain (including
  `integration-podman` and uncached `integration`). `tag-guard` still accepts tags on `release/*`.
- `ci/check-ci-guards.sh` and `.operator-shared/specs/ci/ci-pipeline.md`/`.operator-shared/specs/release/release-branching.md`
  updates move with this.

## Ruleset changes (manual admin actions)

- Add the `merge_queue` rule to `protect release branches`.
- Raise `check_response_timeout_minutes` from 60 to 120 on both rulesets so a busy-runner wait plus the queue run
  does not eject entries.
- Keep `max_entries_to_build`/group size at 5, or lower it to 1–2 if queue builds compete with PR runs (lowering
  trades merge throughput for less contention).

## Implementation touchpoints

- `.github/workflows/ci.yml`: integration PR arm label-only + `merge_group` arm; drop `push release/*` branch
  trigger and reader clause; remove release-push cache gating; keep writer on `main`.
- `.github/workflows/msb-pr.yml`: persist label condition for journeys (`run-msb-journeys`); merge-group harness
  classification belongs to the msb-shards subspec.
- `ci/check-ci-guards.sh` and `test/scripts/ci_guards_test.go`: release-push removal, integration clauses, label
  conditions, required contexts; `ci/event-base.sh` unaffected (supports `merge_group`).
- Specs: `ci-pipeline.md` (merge queue, release parity, labels, timeout), `release-branching.md`.

## Verification

- Guard fixtures and `make check-docs`; no queue-timeout or ruleset change can be verified from a PR alone — the
  admin action must land with or before the workflow change so required contexts resolve on both rulesets.
