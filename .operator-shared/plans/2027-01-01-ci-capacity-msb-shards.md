---
description: 'CI-capacity subspec 4: four msb journeys shards, journeys on the merge queue with smoke on the PR, merge-group harness classification, and five required msb contexts.'
read_if: 'Implementing msb journeys shards (group-a..d), four-shard matrices, merge_group harness classification, run-msb-journeys preflight, or the required msb check contexts.'
---

# CI capacity: msb shards and queue placement

Subspec 4 of the CI runner-capacity split. Siblings: [triggers and nightly](2027-01-01-ci-capacity-triggers-nightly.md),
[PR gating and cache](2027-01-01-ci-capacity-pr-cache.md), [merge queue](2027-01-01-ci-capacity-merge-queue.md).

## Constraint and facts

GitHub Free caps the org at 20 concurrent hosted jobs; `msb (pull request)` was ~33% of measured slot-minutes. The
merge queue is the authoritative pre-merge run on the landed batch SHA; skipped required checks report success.

- Warm two-shard run (`msb-pr`, run `53166762119`, 2027-01-01): `group-a` (37 cells) 9m19s cells, first cell 38s,
  job 10m19s; `group-b` (45 cells) 13m04s cells, first cell 2m15s, job 14m17s.
- Warm per-image prebuild 12–25s for most harnesses (outliers `hermes` ~1m15–1m23, `qwen-code` 39–51s, `pi`
  16–35s). Per-harness cell work totals ~37m40s.
- Shards prebuild only their selected harnesses; there is no cross-shard image handoff. Harness-specific images are
  disjoint across shards (built once); shared base/tool/guest stages repeat per shard only on a cache miss
  (4× instead of 2×). The public read-only cache (PR/cache subspec) keeps fork PRs warm; fork PRs still cannot write.
- Nightly `msb` smoke is the only `:msb-buildcache` writer; PR/queue runs read.

## Four-shard partition

Replace `HarnessGroups` in `test/msb/journeys/shards.go` with four disjoint, exhaustive groups balanced on the
recorded cell work (rebalance against fresh recordings before landing):

| Shard | Harnesses | Cell work |
|---|---|---:|
| `group-a` | `opencode2`, `goose` | 11m20s |
| `group-b` | `claude-code`, `qwen-code` | 9m03s |
| `group-c` | `codex`, `hermes`, `kimi-code` | 9m36s |
| `group-d` | `mistral-vibe`, `oh-my-pi`, `pi`, `grok-build` | 7m39s |

- Estimated runtime: first cell ~20–75s, cells ~4.5–6.5m (opencode2 shard ~6–7m), job wall ~5–7.5m, queue critical
  path ~7m instead of ~14m; total runner slot-minutes roughly unchanged (~25–26m vs ~24.6m) plus two fixed runner
  setups.
- `opencode2` dominates one shard because shards partition whole harnesses; only splitting harnesses across shards
  (not supported) would balance it further.

## Stage contract

- **Smoke**: runs on the ready PR when `harness=true`; skipped on `merge_group` (PR run is the verdict); nightly runs
  smoke + all four journeys shards.
- **Journeys**: run on `merge_group` when `harness=true`; label-only on the ready PR (`run-msb-journeys`, persistent
  label semantics from the merge-queue subspec); nightly.
- **Merge-group classification**: `msb-pr.yml` stops skipping `merge_group`; its gate classifies the merge-group diff
  through `ci/event-base.sh` (`merge_group.base_sha` already supported) after the pinned Go setup; `harness` fail-closed
  on an undecidable base.
- **Matrices**: both `msb.yml` and `msb-pr.yml` fan out smoke plus all four journeys shards
  (`group-a`..`group-d`) with `fail-fast: false`; `msb.yml` keeps smoke as the only cache writer
  (`cache-write: matrix.suite == 'smoke'`); `msb-pr.yml` stays read-only (`packages: read`; public anonymous cache
  read for forks handled by the PR/cache subspec).
- **Required contexts (manual ruleset action)**: add the five msb contexts to `protect main` and
  `protect release branches`: `msb (smoke) / msb (nested)` and `msb (journeys, group-a) / msb (nested)` through
  `msb (journeys, group-d) / msb (nested)`. Smoke runs on PR and skips on queue; journeys run on queue and skip on
  PR; non-harness changes skip both and report success.
- Queue timeout 120m is set by the merge-queue subspec.

## Implementation touchpoints

- `test/msb/journeys/shards.go`; `test/msb/journeys/shards_test.go` (exhaustive/disjoint partition, matrix bindings
  for all four shard names, selector behavior); `test/scripts/msb_targets_test.go` where `SHARD` is exercised.
- `.github/workflows/msb-pr.yml`: `merge_group` classification (harness job no longer skips it), journeys run on
  `merge_group` harness=true, smoke on ready PR harness=true, persistent `run-msb-journeys` label preflight, four
  shard matrix entries, read-only permissions.
- `.github/workflows/msb.yml`: four journeys shard entries in the fromJSON matrix (plus smoke), smoke-only
  cache write.
- `ci/check-ci-guards.sh` and `test/scripts/ci_guards_test.go`: four shard entries in both callers, merge_group
  classification, smoke/journeys conditions, read-only split.
- Specs: `.operator-shared/specs/ci/hosted-msb-workflows.md`; `ci-pipeline.md` for the required-context list.

## Verification

- `make test PKGS='./test/msb/journeys/...'` (shards partition/matrix tests), `make ci-guards-check`,
  `make check-docs`; a real `msb` run (nightly/dispatch or label) records fresh group timings for the partition.
