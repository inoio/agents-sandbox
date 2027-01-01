---
description: 'Proposal to redistribute CI jobs across draft, ready-PR, merge-queue, post-merge, nightly and weekly stages to fit the GitHub Free 20-job cap, with per-job nightly failure issues.'
read_if: 'Reducing GitHub Actions queueing; moving integration/msb journeys to merge_group; skipping draft PR CI; dropping post-merge duplicates; nightly workflow and scheduled-failure issue coverage.'
---

# CI runner-capacity matrix

Status: proposal; decisions Q1–Q7 applied below, including option 1 (queue timeout 120m), four msb journeys
shards, and a public read-only BuildKit cache for fork PRs.

## Constraint

`inoio` is on GitHub Free: 20 concurrent GitHub-hosted jobs for the whole organization, shared across all repos
(`docs.github.com/en/actions/reference/limits`). Measured on 2027-01-01 (200 runs, 100 min): concurrency peaks at
exactly 20; 40 queued runs / 90 queued jobs; up to ~45 min queue wait. Load shares in that window: `ci` PR 39%,
`msb (pull request)` 33%, `mutation` 18%, `CodeQL` 10%. Each push to a PR currently triggers ~15 jobs.

Facts that shape the split:

- Every push to `main` in the sampled history had the same `head_sha` as a successful `ci` `merge_group` run on that
  SHA (0 unmatched of the last 11 merges). The queue commit is the commit that lands.
- PR runs test a synthetic merge ref against the then-current base; queue runs test the batch that lands. The queue
  is the authoritative pre-merge run and the only place batch interactions are exercised.
- A required check skipped by its `if` reports success. Required contexts can therefore stay the same while actual
  execution moves between PR and merge queue per job.
- `test` and `hermetic` are not redundant: `test` (`make coverage-junit`) runs the default suite once in the normal
  checkout/env with coverage/junit and exercises non-root fixtures; `hermetic` runs the same suite twice under a
  module copy, scrubbed env, loopback netns and uid 0 with sentinels, and skips `chmod`-based non-root fixtures.
- `mutation` must stay on the ready PR per commit (advisory, before merge); nobody triages survivors after merge.
- Draft PRs need no full gate; `pull_request.types` gains `ready_for_review`, and marking ready triggers the ready-PR
  run. Cheap checks (`changes`, `changelog`, `lint`) still run on drafts.
- Labels are the pre-flight path for merge-queue failures: a queue failure is inspectable from the merge-group run and
  the PR, and the matching `run-*` label re-runs the failed suite on the PR head before re-enqueueing.

## Target matrix

Legend: `✓` runs; `—` skipped (success-on-skip for required checks); `harness` = `classify-changes` output
`harness=true`; `label` = only with the named opt-in label on the PR. Merge queue and post-merge rules apply
uniformly to `main` and `release/*` once the release branches ruleset carries the same merge queue rule.

| Job(s) | Draft PR | Ready PR (per push) | Merge queue | Push `main` | Push `release/*` | Tag | Nightly | Weekly | PR label |
|---|---|---|---|---|---|---|---|---|---|
| `changes` | ✓ | ✓ | — | ✓ | — | forced true | — | — | — |
| `changelog` | ✓ | ✓ | shape only | — | — | — | — | — | — |
| `lint` | ✓ | ✓ | ✓ | — | — | ✓ | — | — | — |
| `test`, `race`, `deadcode` | — | ✓ | ✓ | — | — | ✓ | — | — | — |
| `hermetic` | — | ✓ | — | — | — | ✓ | — | — | — |
| `mutation` (advisory) | — | ✓ | — | — | — | — | — | — | — |
| `CodeQL` `actions`, `go` | — | ✓ | — | — | — | — | — | ✓ | — |
| `CodeQL` `ruby` | — | — | — | — | — | — | — | ✓ | — |
| `vulncheck` | — | — | — | — | — | ✓ | ✓ | — | — |
| `integration (docker build)` reader | — | label | ✓ | — | — | ✓ uncached | — | — | `run-integration` |
| `integration-cache-writer` | — | — | — | ✓ (image-affecting only) | — | — | — | — | — |
| `integration-fresh` | — | — | — | — | — | — | ✓ | — | — |
| `integration-podman` | — | label | — | — | — | ✓ | ✓ | — | `run-integration-podman` |
| `reviewed-releases` | — | — | — | — | — | — | ✓ | — | — |
| `msb (smoke)` | — | ✓ harness | — | — | — | — | ✓ | — | — |
| `msb (journeys, group-a..d)` | — | label | ✓ harness | — | — | — | ✓ | — | `run-msb-journeys` |
| `fuzz` (discover + 12 targets) | — | — | — | — | — | — | ✓ 15m | — | dispatch |
| `backport-audit` | — | — | — | — | — | — | ✓ | — | dispatch |

Draft gating condition: `github.event_name != 'pull_request' || github.event.pull_request.draft != true` (the cheap
`changes`/`changelog`/`lint` trio omit it and run on drafts too). A ready PR push runs everything in its column.

## Per-stage contract

### Ready PR (`pull_request`, non-draft, `synchronize` cancels superseded runs)

- Cheap and fast required checks: `changes`, `changelog`, `lint`, `test`, `race`, `deadcode`, `hermetic`.
- `mutation`: automatic per code-changing push, cancel-in-progress per ref, advisory as today (runs on ready PRs
  only, not drafts).
- `msb (smoke)`: only when `harness=true`.
- `CodeQL`: `actions` and `go` only; `ruby` only in the weekly run (it scans only the Jekyll `Gemfile`, and
  `docs/**` is in `paths-ignore`).
- Label-only preflight: `run-integration` runs the `integration` reader; `run-msb-journeys` runs all four journeys
  shards; `run-integration-podman` keeps its current opt-in semantics.
- No `vulncheck`, no `fuzz`, no `integration` by default, no `msb` journeys by default.

### Merge queue (`merge_group`, authoritative on the landed batch SHA; `main` and `release/*`)

- `changelog` shape-only, `lint`, `test`, `race`, `deadcode`.
- `integration (docker build)` reader (moved off the PR path): one cached build per merged batch instead of one per
  PR push.
- `msb (journeys, group-a..d)` when `harness=true` (new: classify the merge-group diff with
  `ci/event-base.sh`'s `merge_group.base_sha`; `msb-pr.yml` no longer skips `merge_group`); `msb (smoke)` stays
  skipped here because the PR smoke run is the verdict.
- Queue jobs are required contexts; PR-side skipped required checks report success.

### Labels and re-running

- Labels are persistent (current `run-integration-podman` behavior): the labeled job runs when the label is applied
  and on every subsequent ready-PR `synchronize` while the label remains. Changing the head after a failure therefore
  re-runs the preflight automatically; remove the label after the queue passes to stop paying for it.
- Re-run without a new commit: GitHub's "Re-run failed jobs" on the existing run re-executes the job. If a fresh
  workflow run on the same SHA is wanted, remove and re-add the label (the `labeled` event fires again). This is why
  event-only label semantics were rejected: a fixed push would silently skip preflight until the label was toggled.
- Label-triggered jobs may run on a draft when the label is applied.

### Post-merge `push main`

- `changes` (to gate the writer by `code` and `image`) and `integration-cache-writer` when the changeset is
  image-affecting. The writer exists to keep the GHCR build cache fresh (`packages: write`, single writer); it is
  cache maintenance, not a duplicate gate.
- Narrowing the writer: add a classifier output `image` whose pattern is
  `^(internal/sandbox/image/|internal/agent/|internal/sandbox/guest/|internal/sandbox/mounts/)`. Sources checked:
  `internal/sandbox/image/**` renders the Dockerfile and embeds `data/` + `guestcmd/` build-context files;
  `internal/agent/**` supplies every `ImageSpec` (install commands, versions, owned paths), embedded opencode config
  and `ReportingHooks()` files; `internal/sandbox/guest/**` supplies `HelperPath` and the `Event*` names baked into
  rendered hooks/Dockerfile; `internal/sandbox/mounts/**` supplies `WorkspaceMountPath`/`VMHomeDir` baked into
  rendered agent configs. Nothing else feeds the rendered image: `go.mod`/`go.sum` (guestcmd builds stdlib-only with
  `GOPROXY=off`), `Makefile`, `internal/notify/assets` (host-side notify only) and the remaining `internal/sandbox/image`
  helpers (docker client, state, logging) do not change rendered bytes.
  `integration-cache-writer` requires `needs.changes.outputs.code != 'false'` and
  `needs.changes.outputs.image == 'true'`, with `image=true` on an unresolvable base (fail-closed, same as
  `code`/`harness`). A stale cache only costs build time (a miss cannot fail a build); `integration-fresh` and release
  tags prove uncached builds.
- Dropped as duplicates or burst waste: `lint`, `test`, `race`, `deadcode` (same SHA passed `merge_group`),
  `hermetic` (PR gate), `vulncheck` (nightly/tag), `CodeQL` (PR + weekly), `fuzz` (nightly).
- Tags keep today's full validation chain and release gate.

### Release branches

- `protect release branches` gains the same `merge_queue` rule as `protect main` (`MERGE` method, `ALLGREEN`
  grouping, no bypass actors) and the same required contexts, including the five `msb` contexts below. Release
  branch PRs and queue runs behave identically to `main`'s; backport PRs get the same gate without a per-PR-vs-push
  split.
- Post-merge `push: release/*` CI branches are removed: the queue already validated the landed SHA, the cache writer
  is `main`-only (release branches stay import-only), and tags validate the release chain (including
  `integration-podman` and uncached `integration`). `ci/check-ci-guards.sh` and `specs/ci/ci-pipeline.md` updates
  move with this; `tag-guard` still accepts tags on `release/*`.

### Image cache and fork PRs

- The GHCR BuildKit caches (`ghcr.io/inoio/agents-sandbox:buildcache` for `integration`,
  `ghcr.io/inoio/agents-sandbox:msb-buildcache` for the `msb` suites) are **publicly readable**. Writes stay
  token-gated and single-writer as today: `integration-cache-writer` on `main` (`packages: write`) and the nightly
  `msb` smoke job (`packages: write`, `cache-write: matrix.suite == 'smoke'`); PR and queue runs remain read-only
  (`packages: read` or anonymous). Before making a package public, verify it carries only these cache tags and its
  layers contain no secrets or private host CA material (the CI build context uses none); if the package mixes other
  tags, publish the caches under a dedicated public package instead.
- Fork PRs pass the same `cache-ref` as same-repo PRs and import the cache anonymously: the `docker login` steps
  (in `msb-suite.yml` and `ci.yml`'s `integration` reader) run only for same-repo/non-PR runs; a fork gets no token
  and no login, and `AGENTS_SANDBOX_IMAGE_CACHE_FROM` / `AGENTS_SANDBOX_MSB_IMAGE_CACHE_FROM` stay set for it. Anonymous
  `403` is gone once the package is public, so fork PRs get warm prebuilds and warm integration builds like
  same-repo PRs. Fork PRs remain unable to write the cache (`cache-write: false`, no write token).
- No secrets are passed to fork code and `pull_request_target` is not used. A fork PR still needs maintainer
  approval before its first run (existing contract).
- Cache-miss behaviour with four shards: a harness-specific change (`internal/agent` for one agent) misses only that
  harness's agent/final stages and only the shard owning that harness rebuilds it; a shared/base change
  (`internal/sandbox/image` data/Dockerfile, node/Go versions, guest helper, tool-base/trust files) misses the common
  stages and each shard runner rebuilds them independently (4× with four shards, since no cross-shard artifact
  handoff exists and the registry cache holds the old chain until the nightly smoke re-exports it).

### Nightly

- New dedicated workflow `.github/workflows/nightly.yml` (name `nightly`, schedule) carrying the nightly-only `ci`
  jobs: `integration-fresh`, `integration-podman`, `reviewed-releases`, `vulncheck`. This removes
  `lint`/`test`/`race`/`deadcode`/`hermetic`/`changes` from the `ci` schedule.
- Unchanged nightly workflows: `msb` (smoke + journeys shards), `fuzz` (discover + 12 targets × 15m),
  `backport-audit`.
- Weekly: `CodeQL` (`27 4 * * 1`, actions/go/ruby).

### Nightly failure issues (per job)

- `nightly` is added to `.github/workflows/scheduled-failure.yml`'s
  `workflow_run.workflows: [ci, msb, CodeQL, fuzz, backport-audit, nightly]` list;
  `TestScheduledFailureCoversEveryScheduledWorkflow` enforces the list matches every workflow with `schedule:`.
- `ci/report-scheduled-failure.sh` changes from one `[Scheduled failure] <workflow>` issue to one issue **per failed
  job**: title `[Scheduled failure] <workflow>: <job name>`, matched by exact title plus the `github-actions` author.
  For each failed/timed-out job it opens or comments on that job's issue with the run link/attempt, commit, and the
  job link. A failure with no job-level entry (e.g. `startup_failure` or an unreadable job list) falls back to the
  workflow-level `[Scheduled failure] <workflow>` issue so an error never reports silently. The listener's
  per-workflow concurrency group still serializes creates, so two runs cannot open duplicates.
- Resulting nightly issues: `[Scheduled failure] nightly: vulncheck`,
  `[Scheduled failure] nightly: integration (docker build, fresh)`,
  `[Scheduled failure] nightly: integration (podman build)`,
  `[Scheduled failure] nightly: reviewed releases`; msb, fuzz (`fuzz (...)` per target), CodeQL
  (`analyze (go)` etc.) and backport-audit get per-job issues through the same script.
- Nightly jobs must not set `continue-on-error: true`; a job only fires an issue when its failure fails the run.
- Issues never auto-close on a later green run (current contract); closing stays manual. Existing workflow-level
  issues stay until closed manually; new failures use per-job titles.

## Queue latency

The queue critical path is the slowest queue job plus global runner wait. Jobs start in parallel, so the queue's work
is the max of ~6m fast checks, ~13m `integration`, and the journeys shard time, not the sum. The observed 45-minute
waits under the old all-on-PR load were global concurrency contention, so moving PR work off the shared 20 slots is
the primary latency fix; four journeys shards cut the remaining critical path.

Measured warm two-shard run (successful `msb-pr`, run `53166762119`, 2027-01-01):

| | Cells | Cell wall | Prebuild → first cell | Job wall |
|---|---:|---:|---:|---:|
| `group-a` (`opencode2`, `kimi-code`, `mistral-vibe`, `oh-my-pi`) | 37 | 9m19s | 38s | 10m19s |
| `group-b` (`claude-code`, `codex`, `hermes`, `qwen-code`, `pi`, `goose`, `grok-build`) | 45 | 13m04s | 2m15s | 14m17s |

Warm per-image prebuild is 12–25s for most harnesses (outliers `hermes` ~1m15–1m23, `qwen-code` 39–51s, `pi`
16–35s); per-harness cell work totals ~37m40s. Four-shard candidate balanced on that work (rebalance against fresh
recordings):

| Shard | Harnesses | Cell work |
|---|---|---:|
| `group-a` | `opencode2`, `goose` | 11m20s |
| `group-b` | `claude-code`, `qwen-code` | 9m03s |
| `group-c` | `codex`, `hermes`, `kimi-code` | 9m36s |
| `group-d` | `mistral-vibe`, `oh-my-pi`, `pi`, `grok-build` | 7m39s |

Estimated four-shard runtime: first cell ~20–75s, cells ~4.5–6.5m (opencode2 shard ~6–7m), job wall ~5–7.5m,
overall queue critical path ~7m instead of ~14m, with total runner slot-minutes roughly unchanged (~25–26m versus
~24.6m) because cell work is conserved and each shard prebuilds only its own disjoint harness images. The extra cost
is two more fixed runner setups and, on a shared/base cache miss, the shared stages rebuilt per shard (4× instead of
2×; see "Image cache and fork PRs").

Options considered:

1. **Proposed queue set with more timeout headroom** — fast checks + `integration` + journeys shards in parallel;
   raise the ruleset's `check_response_timeout_minutes` from 60 to 120 (GitHub accepts 1–360) so a busy-runner wait
   plus the run does not eject the entry. Keep the queue `max_entries_to_build`/group size at 5 or lower it to 1–2
   if queue builds compete with PR runs (lowering trades merge throughput for less queue/PR contention).
2. **Four journeys shards** — the four groups above. Harness groups are disjoint, so harness-specific image builds
   happen once across all shards; only shared/base-layer misses repeat per shard. The opencode2 shard is the largest
   because shards partition whole harnesses (only splitting harnesses across shards would balance it further, which
   is not supported).
3. **Move `msb (smoke)` into the queue too** — smoke (~6m) fits under the journeys critical path, so queue latency
   does not grow while the per-push PR smoke cost disappears. Loses the early smoke signal on the PR; label
   `run-msb` becomes the PR preflight. Simpler ruleset (all msb contexts queue-only). Not adopted.
4. **Self-hosted KVM runner for the msb suites** — jobs on self-hosted runners do not count against the 20-job cap,
   and the journeys are the biggest queue consumer. Needs a maintained Linux host with `/dev/kvm` and the msb
   runtime; separate infrastructure and security surface. Fallback if latency stays material.
5. **Raise the cap** — upgrade the org plan (Pro 40, Team 60) or ask GitHub Support to increase the Free-plan
   concurrency limit; no workflow redesign, no engineering cost beyond billing/support. Fallback.
6. **Do not gate harness changes on journeys in the queue** — keeps queue small/fast, but drops the formal required
   check you asked for; rejected.

Decision: options 1 and 2 are adopted — timeout 120m, four journeys shards (`group-a`..`group-d`), and the public
read-only BuildKit cache so fork PRs get the same warm prebuilds rather than cold per-shard rebuilds. Options 4/5
remain fallbacks if queue latency stays material.

## Implementation touchpoints

- `.github/workflows/ci.yml`: add `ready_for_review` to `on.pull_request.types`; draft gating (cheap trio
  exempt); `integration` PR arm label-only plus a `merge_group` arm; writer gated on `image`; drop
  `lint`/`test`/`race`/`deadcode`/`hermetic`/`vulncheck`/`CodeQL`/`fuzz` from post-merge main/release pushes;
  remove schedule from the Go jobs and `release/*` from `on.push.branches`; move the four nightly jobs to
  `nightly.yml`.
- `internal/devtool/classify`: add `Image` result/output (`image=`) with the `image` pattern and tests;
  `ci/check-ci-guards.sh` pins the emitted outputs and writer condition.
- `.github/workflows/msb-pr.yml`, `msb.yml`, `test/msb/journeys/shards.go`: replace the two `HarnessGroups` with the
  four groups above (`group-a`..`group-d`); both callers' matrices fan out all four journeys shards (plus smoke);
  classify and run journeys on `merge_group`; keep smoke on the ready PR (harness gated); pass `cache-ref` for fork
  PRs too and gate `docker login` on same-repo/non-PR; keep read-only permissions; `shards_test.go` and
  `ci/check-ci-guards.sh` pin the four-group partition, every matrix entry, and the cache-ref/login split.
- Public read-only cache: make the `:buildcache` and `:msb-buildcache` package(s) public after the content check;
  adjustment to `ci.yml`'s `integration` reader login/cache-from condition and `msb-suite.yml`'s login condition so
  fork PRs import anonymously with no token. Writers and `cache-write` conditions unchanged.
- New `.github/workflows/nightly.yml`; `.github/workflows/scheduled-failure.yml` list; `ci/report-scheduled-failure.sh`
  per-job issues + `test/scripts/scheduled_failure_test.go`; `.github/workflows/fuzz.yml` drops `push: main`;
  `.github/workflows/codeql.yml` drops `push: main` and makes `ruby` schedule/dispatch-only.
- `.github/workflows/mutation.yml`: draft gating only; trigger and advisory contract unchanged.
- Rulesets (manual admin actions): add the five `msb` contexts
  (`msb (smoke) / msb (nested)` and `msb (journeys, group-a) / msb (nested)` through
  `msb (journeys, group-d) / msb (nested)`) to `protect main` and `protect release branches`; add the
  `merge_queue` rule to `protect release branches`; raise `check_response_timeout_minutes` to 120.
- Contracts and guards: `ci/check-ci-guards.sh` (event set, `ready_for_review`, merge_group clauses, image output,
  four msb shards, public-cache login split, nightly job counts, scheduled list), `test/scripts/ci_guards_test.go`,
  `test/scripts/scheduled_failure_test.go`, `.operator-shared/specs/ci/ci-pipeline.md`, `auxiliary-workflows.md`,
  `hosted-msb-workflows.md`, `mutation-testing.md`, and the index/catalog for `nightly.yml`.

## Decisions settled

- Labels are persistent; re-run via new push, "Re-run failed jobs", or label toggle (Q1).
- The five `msb` contexts (smoke + four journeys shards) are formal required checks on both rulesets (Q2).
- Queue latency: option 1 (timeout 120m) and option 2 (four journeys shards) adopted; public read-only BuildKit
  cache gives fork PRs the same warm cache, with no 2-shard fork fallback (Q3).
- Nightly failure issues are per job, title `[Scheduled failure] <workflow>: <job>` (Q4).
- Cache writer is narrowed to the `image` classification above (Q5).
- Release branches adopt the same merge queue and required checks; post-merge `push release/*` CI is removed (Q6).
- Drafts keep `changes`, `changelog`, `lint`; the rest wait for `ready_for_review` (Q7).
