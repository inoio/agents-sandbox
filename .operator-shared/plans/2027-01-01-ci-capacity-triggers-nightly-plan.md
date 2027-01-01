---
description: 'TDD plan for CI capacity subspec 1: nightly.yml extraction, post-merge push-main trigger trims, and per-job scheduled-failure issues.'
read_if: 'Executing CI trigger cleanup: nightly.yml, ci.yml main-push exclusions, fuzz.yml/codeql.yml push removal, ci/report-scheduled-failure.sh per-job titles, ci/check-ci-guards.sh trigger pins.'
---

# CI capacity: post-merge triggers and nightly implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use `superpowers:subagent-driven-development` or
> `superpowers:executing-plans` to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Stop re-running the full validation chain on `push main`, move the scheduled validations into a dedicated
`nightly` workflow, and report scheduled failures per failed job.

**Architecture:** `nightly.yml` becomes the single schedule owner for `integration-fresh`, `integration-podman`,
`reviewed-releases`, and `vulncheck`; `ci.yml` keeps its PR/merge-queue/tag/release-push/dispatch arms but excludes
main pushes from its validation jobs. `fuzz.yml` and `codeql.yml` drop `push main`, and the failure reporter opens one
workflow-run issue per failed job with the existing workflow-level title as fallback.

**Tech Stack:** GitHub Actions YAML, Bash, Go test harnesses (`test/scripts`), `jq`, `gh`.

**Spec:** `.operator-shared/plans/2027-01-01-ci-capacity-triggers-nightly.md`

## Global Constraints

- A required check skipped by its `if` reports success; do not remove or rename the required check jobs.
- Tags keep the full validation chain and `release.needs`; release-branch pushes keep their current validation until
  the merge-queue subspec lands.
- The post-merge exclusion is exactly `github.event_name != 'push' || github.ref != 'refs/heads/main'`; a
  `workflow_dispatch` on `main` still runs.
- `nightly` cron is `"43 2 * * *"` (the old `ci.yml` slot, clear of fuzz `17 3`, msb `53 3`, CodeQL `27 4 Mon`, and
  backport-audit `23 4`).
- Nightly jobs set no `continue-on-error: true` and every job keeps a numeric `timeout-minutes`.
- `integration-podman` remains in `ci.yml` for tags, dispatch, and `run-integration-podman`; its nightly copy is the
  schedule arm. `vulncheck` remains in `ci.yml` for PR/tag/dispatch; its nightly copy is the schedule arm.
- The `scheduled-failure.yml` listener list is `[msb, CodeQL, fuzz, backport-audit, nightly]`: `ci` leaves the list
  because its `schedule:` trigger is removed, and `nightly` joins it.

## Review Focus

1. A scheduled failure with no job-level entry (unreadable jobs API or zero failed/timed-out jobs, e.g.
   `startup_failure`) must still open the workflow-level `[Scheduled failure] <workflow>` issue, not exit silently.
2. A stale or missing `workflow_run.workflows` entry (`ci` left in, `nightly` absent) must fail
   `TestScheduledFailureCoversEveryScheduledWorkflow`.
3. The main-push exclusion must not skip tags, release-branch pushes, PRs, or manual dispatches; the exact condition
   token is pinned by the CI guard.
4. After dropping `push` from `fuzz.yml` and `codeql.yml`, dispatch/schedule behavior must stay: fuzz uses the
   dispatch input or `15m` on schedule, and CodeQL's `ruby` entry runs only on schedule/dispatch, not PRs.
5. A nightly job must fail the `nightly` run: no `continue-on-error`, and every job carries `timeout-minutes` so the
   reporter fires and the job cannot hang unbounded.

---

### Task 1: Per-job scheduled-failure reporting

**Files:**
- Modify: `ci/report-scheduled-failure.sh`
- Test: `test/scripts/scheduled_failure_test.go`

**Interfaces:**
- Consumes: the existing env contract `WORKFLOW_NAME`, `RUN_ID`, `RUN_ATTEMPT`, `RUN_URL`, `HEAD_SHA`, `GH_REPO`,
  `GH_TOKEN`; the existing fake-`gh` harness in `scheduled_failure_test.go` (`runScheduledFailure`,
  `scheduledFailureFakeGh`).
- Produces: issue titles `[Scheduled failure] <workflow>: <job name>` per failed/timed-out job and the fallback
  `[Scheduled failure] <workflow>` when the job list is unreadable or yields no failed jobs.

- [ ] **Step 1: Extend the test harness and add the failing cases**

In `test/scripts/scheduled_failure_test.go`:

- Extend `runScheduledFailure` / `scheduledFailureFakeGh` so every `gh issue create` and `gh issue comment` call's
  argv and body are appended to one capture file (or a per-call directory), not overwritten by a later call.
- Update `TestScheduledFailureReport` to assert the new per-job titles and bodies:
  - Jobs: `integration (podman build)` (failure, `https://x/2`), `msb` (timed_out, `https://x/3`), `lint` (success),
    `skipped` (cancelled).
  - `"opens an issue per failed job"`: empty issue list; expect two `issue create` calls, titles
    `[Scheduled failure] ci: integration (podman build)` and `[Scheduled failure] ci: msb`, each body containing
    `https://github.com/o/r/actions/runs/42/attempts/2`, `Commit: abc123`, and its job link; no `lint`/`skipped`
    title or body.
  - `"comments on each job's open issue"`: issue list holds the bot-authored `[Scheduled failure] ci: msb` and a
    human-authored `[Scheduled failure] ci: integration (podman build)`; expect one comment on the bot issue and one
    create for the other title.
  - `"falls back to the workflow issue when the job list cannot be read"`: jobs document empty; expect one create
    titled `[Scheduled failure] ci`, body containing `job list could not be read`.
  - `"falls back to the workflow issue when no job failed"`: jobs document has only `success`/`cancelled`; expect one
    create titled `[Scheduled failure] ci`, body containing `none reported; see the run`.
  - Keep `"a failed issue lookup creates nothing"` and make it assert no create/comment capture was written.

- [ ] **Step 2: Run the test to verify it fails**

Run: `make test PKGS='./test/scripts/...' TEST='^TestScheduledFailureReport$'`
Expected: FAIL on the old single workflow-title behavior.

- [ ] **Step 3: Implement per-job reporting in `ci/report-scheduled-failure.sh`**

Structure the script as:

```bash
: "${WORKFLOW_NAME:?}" "${RUN_ID:?}" "${RUN_ATTEMPT:?}" "${RUN_URL:?}" "${HEAD_SHA:?}" "${GH_REPO:?}"

# Each failure row is "<job name><TAB><job html_url>".
if failed_jobs="$(gh api --paginate "repos/${GH_REPO}/actions/runs/${RUN_ID}/attempts/${RUN_ATTEMPT}/jobs" \
  --jq '.jobs[] | select(.conclusion == "failure" or .conclusion == "timed_out") | [.name, .html_url] | @tsv')"; then
  job_list_readable=true
else
  job_list_readable=false
  failed_jobs=""
fi

report_issue() { # $1 = issue title, $2 = body file
  ISSUE_TITLE="$1" gh issue list --state open --limit 5000 --json number,title,author \
    --jq '[.[] | select(.title == env.ISSUE_TITLE and .author.login == "app/github-actions")][0].number // empty'
}
```

- For each non-empty `failed_jobs` line split with `IFS=$'\t' read -r job_name job_url`, write a body to a temp file:

```text
Scheduled run of <WORKFLOW_NAME> failed: <RUN_URL>/attempts/<RUN_ATTEMPT>

Commit: <HEAD_SHA>

Failed job: <job_name> (<job_url>)
```

  Look it up with `report_issue "[Scheduled failure] ${WORKFLOW_NAME}: ${job_name}"`; comment on the open number or
  create with that title.
- When `job_list_readable=false` or the loop found no failed jobs, report the fallback workflow-level issue:
  title `[Scheduled failure] ${WORKFLOW_NAME}`, body using the existing layout with `Failed jobs:` listing
  `- the job list could not be read; see the run` when unreadable or `- none reported; see the run` when empty.
- Keep `set -euo pipefail`, the `mktemp` body file/trap, and the exact-title plus `app/github-actions` author match.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `make test PKGS='./test/scripts/...' TEST='^TestScheduledFailureReport$'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add ci/report-scheduled-failure.sh test/scripts/scheduled_failure_test.go
git commit -m "report scheduled failures per failed job"
```

---

### Task 2: Extract `nightly.yml` and remove the `ci.yml` schedule

**Files:**
- Create: `.github/workflows/nightly.yml`
- Modify: `.github/workflows/ci.yml`
- Modify: `.github/workflows/scheduled-failure.yml`
- Modify: `ci/check-ci-guards.sh`
- Test: `test/scripts/ci_guards_test.go`, `test/scripts/scheduled_failure_test.go`

**Interfaces:**
- Consumes: the existing `integration-fresh`, `integration-podman`, `reviewed-releases`, and `vulncheck` job blocks
  in `ci.yml`.
- Produces: a workflow named `nightly` with `schedule:` cron `"43 2 * * *"` and exactly those four jobs; `ci.yml`
  with no `schedule:` trigger, no `integration-fresh`/`reviewed-releases` jobs, and a podman job with no schedule clause.

- [ ] **Step 1: Add the failing guard and listener tests**

In `test/scripts/ci_guards_test.go` add fixtures and subtests:

- Add `ciGuardsNightlyContent` (valid: `name: nightly`, `on.schedule.cron: "43 2 * * *"`, the four jobs each with
  `timeout-minutes`) and write it in `newCIGuardsFixture`.
- Subtest `"ci.yml reintroducing a schedule"` inserts a `schedule:` trigger into `ci.yml`; expect exit 1 and
  `ci.yml: declares a schedule trigger (scheduled work lives in nightly.yml)`.
- Subtest `"nightly.yml missing a job"` removes the `vulncheck` job from the nightly fixture; expect
  `nightly.yml: 'vulncheck' job is missing`.
- Subtest `"nightly.yml setting continue-on-error"` adds `continue-on-error: true` to a nightly job; expect
  `nightly.yml: sets continue-on-error (a failed job must fail the run)`.
- Subtest `"nightly job missing a timeout"` removes a nightly job's `timeout-minutes`; expect the existing
  `is missing a job-level timeout-minutes` diagnostic naming `nightly.yml`.
- Run `TestScheduledFailureCoversEveryScheduledWorkflow` after adding nightly — it must fail until the listener list
  matches (the existing test reads the workflow list dynamically; no new test code is required for it).

- [ ] **Step 2: Run the tests to verify they fail**

Run: `make test PKGS='./test/scripts/...' TEST='^TestCIGuards$'`
Expected: FAIL (no trigger assertions yet).

- [ ] **Step 3: Create `nightly.yml`, trim `ci.yml`, and update the listener**

- Create `.github/workflows/nightly.yml`:

```yaml
name: nightly

on:
  schedule:
    - cron: "43 2 * * *"

permissions:
  contents: read

jobs:
```

  Move/copy from `ci.yml`:
  - `integration-fresh` (unchanged job id, `name: integration (docker build, fresh)`, 40m timeout, uncached env).
  - `integration-podman` (job id/name unchanged, 60m timeout, same podman setup; drop `needs: [changes]` and the
    event `if`).
  - `reviewed-releases` (job id/name `reviewed releases`, `permissions: contents: read, issues: write`, 10m timeout,
    same steps/env).
  - `vulncheck` (job id/name `vulncheck`, 15m timeout, checkout, setup-go, `make vulncheck`).

  Do not add `continue-on-error`.
- In `.github/workflows/ci.yml`:
  - Delete the `on.schedule` block and its comment.
  - Delete the `integration-fresh` and `reviewed-releases` jobs.
  - In `integration-podman`, remove `github.event_name == 'schedule' ||` from the `if` (keep dispatch, tag, and
    `run-integration-podman` PR label); update its comment to say the nightly copy runs the schedule.
  - Update comments elsewhere that name the `ci` schedule (for example the cache-writer comment's "scheduled
    `integration-fresh` job") to name the `nightly` workflow.
- In `.github/workflows/scheduled-failure.yml` set:
  `workflows: [msb, CodeQL, fuzz, backport-audit, nightly]` (remove `ci`, add `nightly`).

- [ ] **Step 4: Add the trigger assertions to `ci/check-ci-guards.sh`**

Near `top_level_on_block` (after its definition), add checks:

- `ci.yml` top-level `on:` must not match `schedule:`; report the message pinned in Step 1.
- `nightly.yml` must exist and its top-level `on:` must declare `schedule:`; report
  `nightly.yml: missing a schedule trigger` when not.
- `nightly.yml` must have every job id `integration-fresh`, `integration-podman`, `reviewed-releases`, `vulncheck`
  via `workflow_job_block`; report the pinned missing-job message.
- `nightly.yml` must not contain `continue-on-error` (trimmed-line/token scan); report the pinned message.
- Update `ciGuardsCIContent` to drop its `schedule:` trigger and the `integration-fresh` job if the fixture still
  needs to pass; keep all other guards' fixtures consistent.

- [ ] **Step 5: Run the tests to verify they pass**

Run: `make ci-guards-check && make ci-guards-check-test`
Expected: PASS, including `TestScheduledFailureCoversEveryScheduledWorkflow` and the new `TestCIGuards` subtests.

- [ ] **Step 6: Commit**

```bash
git add .github/workflows/nightly.yml .github/workflows/ci.yml .github/workflows/scheduled-failure.yml \
  ci/check-ci-guards.sh test/scripts/ci_guards_test.go
git commit -m "extract nightly schedule workflow from ci"
```

---

### Task 3: Drop validation jobs from `push main`

**Files:**
- Modify: `.github/workflows/ci.yml`
- Modify: `ci/check-ci-guards.sh`
- Test: `test/scripts/ci_guards_test.go`

**Interfaces:**
- Consumes: the main-push exclusion expression
  `github.event_name != 'push' || github.ref != 'refs/heads/main'`.
- Produces: `lint`, `test`, `race`, `deadcode`, `hermetic`, and `vulncheck` jobs that run for PR, merge queue, tags,
  release-branch pushes, and dispatches, but skip a main push; `changes` and `integration-cache-writer` still run on
  main push.

- [ ] **Step 1: Add failing guard tests**

In `test/scripts/ci_guards_test.go`:

- Update `ciGuardsCIContent`'s `lint`/`test`/`race`/`deadcode`/`hermetic`/`vulncheck` job `if:` blocks to carry the
  exact main-push exclusion token (matching production).
- Add subtest `"ci.yml validation job running on main push"` replacing `lint`'s exclusion token with
  `!cancelled()`; expect `ci.yml: 'lint' is missing the main-push exclusion (post-merge validation is the queue's)`.
- Add subtest `"ci.yml main-push exclusion inverted"` replacing the token's `!=` with `==` on `test`; expect the same
  diagnostic for `test`.

- [ ] **Step 2: Run the test to verify it fails**

Run: `make test PKGS='./test/scripts/...' TEST='^TestCIGuards$'`
Expected: FAIL.

- [ ] **Step 3: Implement the `ci.yml` conditions**

- `lint`, `test`, `race`, `deadcode`: change job `if:` to
  `if: ${{ !cancelled() && (github.event_name != 'push' || github.ref != 'refs/heads/main') }}`.
- `hermetic`: change job `if:` to
  `if: ${{ !cancelled() && github.event_name != 'merge_group' && (github.event_name != 'push' || github.ref != 'refs/heads/main') }}`.
- `vulncheck`: add `github.event_name != 'push' || github.ref != 'refs/heads/main'` to its `if:` conjunction, keeping
  the existing `!cancelled()`, non-`merge_group`, dispatch/tag/code clauses.
- Leave `changes` (`if: github.event_name != 'merge_group'`) and `integration-cache-writer` unchanged, and update
  comments that say the Go jobs run on every event or that `vulncheck` runs on a main push.

- [ ] **Step 4: Add the guard assertion**

In `ci/check-ci-guards.sh`, after the existing `needs: [changes]` checks, loop over
`lint test race deadcode hermetic vulncheck` and require the exact token
`github.event_name != 'push' || github.ref != 'refs/heads/main'` in `job_block "$job"`; report the pinned
`is missing the main-push exclusion (post-merge validation is the queue's)` message.

- [ ] **Step 5: Run the tests to verify they pass**

Run: `make ci-guards-check && make ci-guards-check-test`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add .github/workflows/ci.yml ci/check-ci-guards.sh test/scripts/ci_guards_test.go
git commit -m "skip validation jobs on post-merge main pushes"
```

---

### Task 4: Drop `push main` from fuzz and CodeQL

**Files:**
- Modify: `.github/workflows/fuzz.yml`
- Modify: `.github/workflows/codeql.yml`
- Modify: `ci/check-ci-guards.sh`
- Test: `test/scripts/ci_guards_test.go`

**Interfaces:**
- Consumes: the existing `top_level_on_block` helper and the CodeQL fixture/`paths-ignore` assertions.
- Produces: `fuzz.yml` with only `schedule` + `workflow_dispatch`; `codeql.yml` with only `pull_request`,
  `schedule`, and `workflow_dispatch`; a CodeQL matrix that omits `ruby` on `pull_request`.

- [ ] **Step 1: Add failing guard tests**

In `test/scripts/ci_guards_test.go`:

- Update `ciGuardsCodeQLContent` to drop its `push:` trigger/paths-ignore block and use the schedule/dispatch-only
  `ruby` matrix line; add `ciGuardsFuzzContent` (schedule + workflow_dispatch, no push) and write it in
  `newCIGuardsFixture`.
- Change the expected CodeQL `paths-ignore` block count from 2 to 1 in `ci/check-ci-guards.sh` and update the
  `"codeql.yml losing a whole paths-ignore block"` test expectation to `expected 1 paths-ignore block(s), found 0`.
- Add subtests:
  - `"fuzz.yml reintroducing a push trigger"`; expect
    `fuzz.yml: has a push trigger (fuzzing is nightly and dispatch only)`.
  - `"codeql.yml reintroducing a push trigger"`; expect
    `codeql.yml: has a push trigger (scanning is PR, weekly schedule, and dispatch only)`.
  - `"codeql.yml running ruby on pull_request"` mutating the matrix line; expect
    `codeql.yml: the matrix does not keep ruby off pull_request`.

- [ ] **Step 2: Run the test to verify it fails**

Run: `make test PKGS='./test/scripts/...' TEST='^TestCIGuards$'`
Expected: FAIL.

- [ ] **Step 3: Edit the workflows**

- `.github/workflows/fuzz.yml`: delete the `on.push` block and merge-budget comment; set
  `FUZZTIME: ${{ github.event_name == 'workflow_dispatch' && inputs.fuzztime || '15m' }}`; update the header comment
  to say nightly and dispatch only.
- `.github/workflows/codeql.yml`: delete the `on.push` block (and its `paths-ignore`); keep `pull_request`
  (with its `paths-ignore`), weekly `schedule`, and `workflow_dispatch`; replace `matrix.include` with:

```yaml
        include: ${{ fromJSON(github.event_name == 'pull_request' && '[{"language":"actions","build-mode":"none"},{"language":"go","build-mode":"autobuild"}]' || '[{"language":"actions","build-mode":"none"},{"language":"go","build-mode":"autobuild"},{"language":"ruby","build-mode":"none"}]') }}
```

  Update the comment explaining that `ruby` scans only the Jekyll `Gemfile` on schedule/dispatch.

- [ ] **Step 4: Add the guard assertions**

In `ci/check-ci-guards.sh` (same trigger section as Task 2):

- `fuzz.yml` top-level `on:` must declare `schedule` and `workflow_dispatch` and must not declare `push`.
- `codeql.yml` top-level `on:` must declare `pull_request`, `schedule`, and `workflow_dispatch`, and must not declare
  `push`.
- Pin the CodeQL matrix line with `contains_trimmed_line` to the exact line above; report the pinned ruby message when
  absent.
- Change `assert_paths_ignore_blocks codeql.yml "$CODEQL_YML" 2` to `1`.

- [ ] **Step 5: Run the tests to verify they pass**

Run: `make ci-guards-check && make ci-guards-check-test`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add .github/workflows/fuzz.yml .github/workflows/codeql.yml ci/check-ci-guards.sh \
  test/scripts/ci_guards_test.go
git commit -m "drop push-main triggers from fuzz and codeql"
```

---

### Task 5: Update specs, docs, index, changelog

**Files:**
- Modify: `.operator-shared/specs/ci/ci-pipeline.md`
- Modify: `.operator-shared/specs/ci/auxiliary-workflows.md`
- Modify: `.operator-shared/specs/ci/quality-gates.md`
- Modify: `.operator-shared/index/tooling.md`
- Modify: `CONTRIBUTING.md`
- Delete: `.operator-shared/plans/2027-01-01-ci-capacity-triggers-nightly.md` and this plan file, with their
  `.operator-shared/plans/catalog.md` entries
- Create: `changelog.d/<PR-number>.changed.md`

**Interfaces:**
- Consumes: the landed workflow behavior from Tasks 1–4.
- Produces: current-state specs and docs; no plan citation from a spec.

- [ ] **Step 1: Update the CI specs**

- `ci-pipeline.md`: say `ci.yml` has no schedule; describe the `nightly` workflow (`43 2 * * *`) owning
  `integration-fresh`, `integration-podman`, `reviewed-releases`, `vulncheck`; describe the post-merge `push main` trim
  (only `changes` and `integration-cache-writer`); update the `vulncheck` trigger list to PR/tag/dispatch/nightly;
  update the podman paragraph and `reviewed-releases` paragraph to name `nightly`; update the guard-invariants bullet
  for the new trigger/nightly assertions.
- `auxiliary-workflows.md`: CodeQL table drops the `push` row and says `ruby` runs only on schedule/dispatch; Fuzz
  table drops the `push` row and the merge budget; Scheduled failure reports says one issue per failed job titled
  `[Scheduled failure] <workflow>: <job name>` with the workflow-level fallback, and the listener list is
  `[msb, CodeQL, fuzz, backport-audit, nightly]`.
- `quality-gates.md`: update the `ci/check-ci-guards.sh` paragraph to mention the pinned trigger assertions
  (`nightly.yml`, `ci.yml` no schedule/main-push exclusion, `fuzz.yml`/`codeql.yml` no push, CodeQL ruby matrix).
- `.operator-shared/index/tooling.md`: add `nightly.yml` to the workflows list and change the `scheduled-failure.yml`
  note to `issue per failed scheduled job (workflow fallback)`.
- `CONTRIBUTING.md`: change fuzz wording from "nightly and on merges that touch them" to nightly only; keep the
  integration/podman scheduled wording accurate if it names `ci`.

- [ ] **Step 2: Retire the plans and add the changelog fragment**

- Delete `.operator-shared/plans/2027-01-01-ci-capacity-triggers-nightly.md` and this plan file, and remove both
  `.operator-shared/plans/catalog.md` entries (leave the three sibling subspecs intact).
- Add `changelog.d/<PR-number>.changed.md` with: `CI no longer re-runs validation on merges to main, runs the scheduled
  checks in a dedicated nightly workflow, and reports scheduled failures per job.`
- Run `make new-changelog-fragment` if a slug helper is preferred; the fragment must use the actual PR number.

- [ ] **Step 3: Run the documentation gates**

Run: `make check-docs`
Expected: PASS (`brain-check` and `docs-linkcheck`).

- [ ] **Step 4: Commit**

```bash
git add .operator-shared/specs/ci .operator-shared/index/tooling.md .operator-shared/plans/catalog.md \
  CONTRIBUTING.md changelog.d
git rm .operator-shared/plans/2027-01-01-ci-capacity-triggers-nightly.md \
  .operator-shared/plans/2027-01-01-ci-capacity-triggers-nightly-plan.md
git commit -m "document nightly workflow and post-merge trigger trim"
```

---

## Final verification

Run the complete gate after the last edit (do not leave an exported `PKGS` override):

```bash
make check
```

Expected: every target `PASS`; `brain-check: ok`; no unformatted files.
