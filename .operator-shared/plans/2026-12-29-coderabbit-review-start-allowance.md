---
description: 'Design for anchoring CodeRabbit allowance slots to the matching CodeRabbit check run started_at, with trigger-time fallback.'
read_if: 'Changing CodeRabbit allowance accounting in internal/devtool/coderabbit or cmd/devtool/coderabbit_allowance.go; coderabbit-allowance spent-until times; gh check-run reads.'
---

# CodeRabbit review-start timestamps in the allowance

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Anchor CodeRabbit allowance slots at the matching `CodeRabbit` check run's `started_at`, falling back to trigger time.

**Architecture:** Add a paginated GitHub check-run reader and CodeRabbit run-title classifier, then a slot-anchor resolver in `coderabbit` that matches charged and pending triggers to eligible check runs on their commit; wire the resolver and 24-hour trigger lookback into `evaluateAllowance`.

**Tech Stack:** Go stdlib, existing `gh.Runner` CLI seam, existing `poll.Clock`, table-driven tests with the fake `gh` runner.

**Spec:** this document's Problem, Goals, Decisions, Interfaces, and Tests sections below.

## Global Constraints

- Prerequisite: the allowance-accounting change is in the base branch (`pairChargedTriggers`, `evaluatePullRequestTriggers`, `trigger` with `at`/`url`/`head`, PR-author pools).
- `allowanceWindowSeconds = 3600`, `triggerLimit = 2`, new `triggerLookbackSeconds = 24 * 60 * 60`.
- Endpoint: `repos/{owner}/{repo}/commits/{commit}/check-runs?check_name=CodeRabbit&filter=all&per_page=100`; filter `name == "CodeRabbit"` and `app.slug == "coderabbitai"`.
- No new Go dependencies; no CodeRabbit API key or network call outside `gh`.
- Keep `Allowance`/`AllowanceForPullRequest` signatures, `Deps`, exit statuses 0/3/1/2, and the `spent until <UTC> (<trigger url>)` line.
- Cutoff is strict: keep anchors in `(now - 3600s, now]`.

Follow-up to the CodeRabbit allowance-accounting design. That model makes the PR author the pool owner and
pairs each trigger with review evidence, charging only a trigger that produced a CodeRabbit review run. This
change keeps that pairing and replaces the charged trigger's timestamp with the matching CodeRabbit check
run's `started_at`. Where the tree still counts raw triggers, land the accounting change first.

## Problem

The allowance anchors each slot at the local trigger time (`@coderabbitai review` comment or
`review-ready` label add). CodeRabbit actually starts a PR review when its `CodeRabbit` check run appears;
the trigger can precede that by seconds or minutes, and a pending or invalidated trigger can be mistaken for
a run. Observed on #1611: `review-ready` at `15:21:16Z`, check run `started_at` `15:21:59Z`, review submitted
`15:24:16Z`.

CodeRabbit's public API cannot answer this retrogradely. `GET /v1/repositories/{id}/pull-requests/{n}/review`
returns only the latest observation for the current head (`requested_at`, `updated_at`, no `started_at`);
the metrics APIs are Enterprise-only and exclude OSS from Review Usage; `/v1/usage` is billing-period usage.
Using them would also add a CodeRabbit API key and region configuration.

GitHub exposes `started_at` on check runs, and CodeRabbit documents that on GitHub its `CodeRabbit` check run
appears once CodeRabbit starts working on the review. GitHub has no repository-wide check-run listing, so the
existing trigger scan identifies candidate PRs and commits; the check runs are read per reviewed commit.

## Goals

- Anchor a charged trigger's one-hour slot at the matched CodeRabbit check run's `started_at` when one is
  available.
- Keep the verdict, exit status, URL, and deterministic two-slot behaviour unchanged.
- Keep the implementation `gh`-only: no CodeRabbit API key, no polling, no launcher changes.
- Fall back to the trigger timestamp when check-run evidence is unavailable, so repositories using commit
  statuses or disabling review progress keep working.
- Never count a skipped, rate-limited, paused, queued, or otherwise unstarted review as a check-run start.

## Non-goals

- Querying CodeRabbit's API for quota, remaining reviews, or review history.
- Replacing the trigger scan with a repository-wide check-run search (GitHub does not offer one).
- Changing the pool owner, trigger syntax, review-pairing rules, request command, or top-up scheduler.
- Proving CodeRabbit's server-side accounting timestamp: the goal is matching the observable review start,
  with a conservative trigger-time fallback.

## Decisions

- **Keep trigger discovery and review pairing as the evidence gate.** A trigger counts only when the existing
  pairing rules charge it (review object or reviewed summary evidence) or keep it pending; check runs supply
  the timestamp, not the charge decision. This avoids counting `Review skipped` or `Review rate limited`
  runs that never produced a review.
- **Read check runs from the reviewed commit.** A charged trigger's paired review evidence carries a commit
  SHA: the review object's `commit_id`, or the summary marker's `coveredCommitId`. Query that commit's check
  runs and cache the result per commit for one evaluation.
- **Recognise CodeRabbit's app, not only the name.** Accept check runs whose `name` is `CodeRabbit` and whose
  `app.slug` is `coderabbitai`. Other apps can publish a check with the same display name.
- **Match eligible runs one-to-one in trigger order.** For charged triggers sorted by trigger time, choose the
  earliest unused eligible check run on the paired commit with
  `trigger.at <= started_at <= min(paired review time, now)`. An earlier run on the same commit belongs to an
  earlier request; a run is never reused. If none matches, use `trigger.at`.
- **Ignore non-review check runs.** A check run with `status` `queued`, no `started_at`, or a title naming a
  no-review outcome (`Review skipped`, `Review paused`, `No files to review`, `Too many files to review`,
  `Incremental review skipped`, `Review rate limited`) is not a start. `Review failed`, `Review cancelled`,
  and `Finished` are started reviews; their slot still runs from `started_at`.
- **Pending triggers may use an in-progress run.** When a trigger is still pending, treat an `unknown` head
  sentinel as unresolved and read the PR's current head commit through the cached PR lookup, then use the
  earliest eligible `status: in_progress` CodeRabbit run whose
  `started_at` is in `[trigger.at, now]`; otherwise keep `trigger.at` until the paired review lands. Once the
  review lands, the charged trigger re-anchors to the run on the reviewed commit.
- **Extend trigger discovery for delayed starts.** Anchoring at a later `started_at` means an older trigger
  can still hold a slot. Page repo comments and issue events back to `now - triggerLookback`, where
  `triggerLookback` is 24 hours; pair and resolve as above, then keep only slots whose anchor is in
  `(now - 3600s, now]`. A trigger older than 24 hours is outside the model. This is a deliberate bound, not a
  guarantee from CodeRabbit.
- **Fallback is trigger time.** A paired review with no matching check run (progress reporting disabled,
  commit-status fallback, or an unrecorded run) anchors at `trigger.at`. A refused or failed check-run read
  fails closed instead (see below). This
  matches the current behaviour and can only report availability earlier than a later start would, never
  charge a different trigger.
- **Fail closed on reads.** A failed check-run listing, a malformed non-empty `started_at`, or a malformed
  PR head read aborts with exit `1` and the existing diagnostic form; no partial verdict is printed. Empty or
  null `started_at` on a queued run is ignored, not an error.
- **Keep the output contract.** `spent until <UTC time> (<trigger url>)` names `anchor + 1h` and the trigger
  URL (comment URL, or PR URL for a label add). The older of the two blocking anchors determines expiry and
  the named URL. Cutoff remains strict: an anchor at exactly `now - 3600s` is outside the window.

## Interfaces

- `internal/devtool/gh`: add `CheckRun` with `ID`, `Name`, `Status`, `Conclusion`, `StartedAt` (nullable
  RFC3339 string), `CompletedAt`, `App.Slug`, and `Output.Title`; add a paginated
  `CheckRuns(ctx, runner, commit string) ([]CheckRun, error)` reading
  `repos/{owner}/{repo}/commits/{commit}/check-runs?check_name=CodeRabbit&filter=all&per_page=100`.
  Pagination follows `total_count` or a short page; dedupe by check-run ID.
- `internal/devtool/prreview`: own the check-run classification helper beside `CodeRabbitNoticeKind`, so the
  no-review title list has one home shared by allowance and review-state code.
- `internal/devtool/coderabbit`: keep `Allowance` / `AllowanceForPullRequest` signatures and `Deps`; add the
  lookback constant, commit→check-run cache, trigger→run matcher, and `anchor` on the slot model. Pairing
  records carry the reviewed commit and current head needed for the two lookups.
- `cmd/devtool/coderabbit_allowance.go`: exit codes (0 free, 3 spent, 1 read failure, 2 usage) and flags
  unchanged; update help text to say the hour is anchored at the matching check run's start with trigger-time
  fallback, and that discovery looks back 24 hours.

## Tests

`internal/devtool/gh/gh_test.go`: check-run decoding, nullable `started_at`, pagination and ID dedupe, and a
read error.

`internal/devtool/coderabbit/allowance_test.go`, using fake listings and a fixed clock:

1. The #1611 shape: trigger `15:21:16`, review commit with check run `started_at` `15:21:59` charges until
   `16:21:59`, not `16:21:16`; the URL is the label PR.
2. A charged trigger with no check run (progress disabled or commit-status fallback) anchors at trigger time;
   a review with only a skipped/rate-limited/paused/too-many-files check run also falls back rather than using
   the notice's timestamp.
3. Wrong app slug, wrong name, started-before-trigger, future `started_at`, queued status, and null
   `started_at` runs are ignored.
4. Two charged triggers on one commit consume two eligible check runs in chronological order; one run is
   never reused, and a trigger with no remaining run falls back to its time.
5. A pending trigger with an in-progress head check run anchors at that run's `started_at`; without one it
   stays at trigger time. When the review later lands on the same commit, the charged slot keeps the same
   anchor.
6. A trigger 90 minutes old whose review started 20 minutes ago still counts (24-hour lookback); a trigger
   older than the lookback does not; an anchor at exactly the one-hour cutoff is excluded.
7. Malformed non-empty `started_at`, check-run listing failure, and pending-head read failure exit `1` with a
   diagnostic and no verdict; repeated commits issue one listing.
8. Existing free/spent, two-slot, URL, and sorting tests keep passing; equal anchors sort deterministically.

`test/scripts/coderabbit_allowance_test.go` and `request_coderabbit_test.go`: extend the fake `gh` to serve
the check-runs path and assert the script still reports the same verdict line and statuses.

## Docs and PR cut

- Update `cmd/devtool` help and `scripts/request-coderabbit-review.sh` header wording that says the hour is
  counted from the request.
- Update `.operator-shared/guides/ai-code-review.md` (order and budget, CodeRabbit OSS plan limits) and
  `.operator-shared/research/coderabbit-oss-plan-limits.md` with the check-run anchor, fallback, and
  24-hour lookback.
- Add a `changelog.d/<PR>.fixed.md` fragment. One PR (M): GitHub check-run reader, classification and
  matching in `internal/devtool/coderabbit`, tests, docs, changelog fragment. No launcher behaviour changes.

## Review Focus

- Two reviews on the same commit must not share one check run; each charged trigger needs its own
  chronological match or a trigger-time fallback.
- CodeRabbit check titles vary with a suffix or detail (`Review skipped: ...`); no-review titles and other
  apps/names must never supply a start time.
- Missing, null, malformed, queued, before-trigger, and future `started_at` values must be distinguished:
  missing is fallback, malformed or a failed listing is exit 1.
- A delayed review can start inside the hour from a trigger older than the hour; the 24-hour lookback and
  anchor-window filter must keep that slot and drop anchors at the cutoff.
- A pending trigger can have an in-progress run on the PR head before review evidence lands; the head read
  and pending-only `in_progress` rule must resolve it without counting completed/no-review runs.

## Implementation plan

Prerequisite: base branch includes the allowance-accounting work (`pairChargedTriggers`,
`evaluatePullRequestTriggers`, PR-author pools, and the extended `trigger` fields in
`internal/devtool/coderabbit/allowance.go`). Rebase this branch before Task 3.

### Task 1: Read commit check runs through `gh`

**Files:**
- Create: `internal/devtool/gh/checkruns.go`
- Test: `internal/devtool/gh/checkruns_test.go`

**Interfaces:**
- Consumes: `gh.Runner`, `gh.RunJSON`, `apiCommand`.
- Produces:
  ```go
  type CheckRun struct {
      ID          int64  `json:"id"`
      Name        string `json:"name"`
      Status      string `json:"status"`
      Conclusion  string `json:"conclusion"`
      StartedAt   *string `json:"started_at"`
      CompletedAt *string `json:"completed_at"`
      App         struct { Slug string `json:"slug"` } `json:"app"`
      Output      struct { Title string `json:"title"` } `json:"output"`
  }

  func CheckRuns(ctx context.Context, runner Runner, commit string) ([]CheckRun, error)
  ```

- [x] **Step 1: Write failing reader tests**

In `internal/devtool/gh/checkruns_test.go`, add `TestCheckRunsPaginatesAndDeduplicates`,
`TestCheckRunsDecodesNullableStartedAt`, and `TestCheckRunsReadError`. Use `RunnerFunc` to assert:
page 1 returns `total_count: 102` with 100 runs, page 2 returns two runs, one repeating an ID from page 1
and one new; `CheckRuns` returns 101 unique runs and requests page 1/page 2 with
`repos/{owner}/{repo}/commits/<sha>/check-runs?check_name=CodeRabbit&filter=all&per_page=100&page=<n>`;
a run with `"started_at": null` yields `StartedAt == nil`; a runner error is returned.

- [x] **Step 2: Run tests and verify they fail**

Run: `go test ./internal/devtool/gh -run TestCheckRuns -v`
Expected: FAIL with `undefined: CheckRun` / `undefined: CheckRuns`.

- [x] **Step 3: Implement `CheckRun` and `CheckRuns`**

In `internal/devtool/gh/checkruns.go`, decode `{"total_count": N, "check_runs": [...]}` from the endpoint
above, paging from 1 until a page is short, empty, or the unique count reaches `total_count`. Deduplicate by
`CheckRun.ID` before appending; return `RunJSON` errors unchanged.

- [x] **Step 4: Run tests and verify they pass**

Run: `go test ./internal/devtool/gh -run TestCheckRuns -v`
Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/devtool/gh/checkruns.go internal/devtool/gh/checkruns_test.go
git commit -m "feat(devtool): read commit check runs"
```

### Task 2: Classify CodeRabbit review check runs

**Files:**
- Modify: `internal/devtool/prreview/summary.go`
- Test: `internal/devtool/prreview/summary_test.go`

**Interfaces:**
- Consumes: none.
- Produces:
  ```go
  const (
      CodeRabbitCheckRunName    = "CodeRabbit"
      CodeRabbitCheckRunAppSlug = "coderabbitai"
  )

  func IsCodeRabbitReviewCheckRun(name, appSlug, title string) bool
  ```

- [x] **Step 1: Write the failing classifier test**

Add `TestIsCodeRabbitReviewCheckRun` in `summary_test.go` with table cases. Accept `CodeRabbit` /
`coderabbitai` with titles `Finished`, `Review in progress`, `Review failed`, `Review cancelled`, and an
unrecognised future title. Refuse another name, another app slug, an empty title, and every no-review title
(`Review skipped`, `Review skipped: excluded by label configuration`, `Review paused`,
`No files to review`, `Too many files to review`, `Incremental review skipped`, `Review rate limited`).

- [x] **Step 2: Run test and verify it fails**

Run: `go test ./internal/devtool/prreview -run TestIsCodeRabbitReviewCheckRun -v`
Expected: FAIL with `undefined: IsCodeRabbitReviewCheckRun`.

- [x] **Step 3: Implement constants and classifier**

In `summary.go`, match the exact name and app slug, reject an empty title, reject titles whose trimmed
prefix matches the documented no-review titles above, and accept the rest.

- [x] **Step 4: Run test and verify it passes**

Run: `go test ./internal/devtool/prreview -run TestIsCodeRabbitReviewCheckRun -v`
Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/devtool/prreview/summary.go internal/devtool/prreview/summary_test.go
git commit -m "feat(devtool): classify CodeRabbit review check runs"
```

### Task 3: Resolve slot anchors from check runs

**Files:**
- Create: `internal/devtool/coderabbit/checkruns.go`
- Test: `internal/devtool/coderabbit/checkruns_test.go`
- Modify: `internal/devtool/coderabbit/allowance.go` (extend `trigger` only)

**Interfaces:**
- Consumes: `gh.CheckRuns`, `gh.PullRequestHead`, `prreview.IsCodeRabbitReviewCheckRun`.
- Produces:
  ```go
  type trigger struct {
      at          time.Time
      url         string
      head        string
      commit      string
      pullRequest int
      pending     bool
      anchor      time.Time
  }

  func resolveSlotAnchors(
      ctx context.Context,
      runner gh.Runner,
      slots []trigger,
      now time.Time,
  ) ([]trigger, error)
  ```

- [x] **Step 1: Write failing resolver tests**

Create `checkruns_test.go` with a fake `RunnerFunc` serving check-run responses and PR head responses.
Add tests `TestResolveSlotAnchorsCharged`, `TestResolveSlotAnchorsOneToOne`,
`TestResolveSlotAnchorsFiltersRuns`, `TestResolveSlotAnchorsPending`, and
`TestResolveSlotAnchorsErrors`:
- charged trigger with run `started_at = trigger + 43s` returns `anchor = started_at`; no matching run
  returns `anchor = trigger.at`;
- two charged triggers on one commit consume two runs in trigger order, never reuse an ID, and a third
  falls back to its trigger time;
- wrong name/app, skipped/rate-limited/paused/too-many-files titles, queued status, nil/empty
  `started_at`, `started_at < trigger.at`, and `started_at > now` are ignored; listing is cached per commit;
- pending uses only `status == "in_progress"` runs on `head`, fetches `PullRequestHead` once per PR when
  `head` is empty, falls back without a run; malformed non-empty `started_at`, failed listing, and failed
  head read return errors.

- [x] **Step 2: Run tests and verify they fail**

Run: `go test ./internal/devtool/coderabbit -run TestResolveSlotAnchors -v`
Expected: FAIL because `resolveSlotAnchors` and the new `trigger` fields do not exist.

- [x] **Step 3: Implement the resolver**

In `checkruns.go`, cache `gh.CheckRuns` by commit and PR head by pull request for one call. Process slots in
ascending `(at, url)` order. For each slot choose the earliest unused eligible run whose parsed UTC
`started_at` is in `[slot.at, now]`, with charged slots on `slot.commit` accepting `in_progress` or
`completed`, and pending slots on `slot.head` accepting only `in_progress`. Use run IDs as the shared
used set; set `anchor = started_at`, else `anchor = slot.at`. Parse a non-empty `started_at` with RFC3339
and wrap errors with the run ID; nil/empty is ignored. Extend `trigger` in `allowance.go` with the fields
above.

- [x] **Step 4: Run tests and verify they pass**

Run: `go test ./internal/devtool/coderabbit -run TestResolveSlotAnchors -v`
Expected: PASS.

- [x] **Step 5: Commit**

```bash
git add internal/devtool/coderabbit/checkruns.go internal/devtool/coderabbit/checkruns_test.go internal/devtool/coderabbit/allowance.go
git commit -m "feat(devtool): resolve CodeRabbit allowance slot anchors"
```

### Task 4: Wire check-run anchors, lookback, and docs into the allowance

**Files:**
- Modify: `internal/devtool/coderabbit/allowance.go`
- Modify: `internal/devtool/coderabbit/allowance_test.go`
- Modify: `internal/devtool/coderabbit/request_test.go`
- Modify: `cmd/devtool/coderabbit_allowance.go`, `cmd/devtool/coderabbit_allowance_test.go`
- Modify: `scripts/request-coderabbit-review.sh`, `test/scripts/coderabbit_allowance_test.go`,
  `test/scripts/request_coderabbit_test.go`
- Modify: `.operator-shared/guides/ai-code-review.md`, `.operator-shared/research/coderabbit-oss-plan-limits.md`
- Create: `changelog.d/<PR>.fixed.md`

**Interfaces:**
- Consumes: `resolveSlotAnchors`, `triggerLookbackSeconds`, `trigger` fields from Task 3.
- Produces: same `Allowance` / `AllowanceForPullRequest` / `Request` signatures; `evaluatePullRequestTriggers`
  gains `now time.Time` and uses `scanCutoff`; `allowanceFromTriggers` sorts by `anchor`.

- [x] **Step 1: Extend the fake and write failing allowance scenarios**

Extend `fakeCoderabbitGH` with `checkRuns map[string][]gh.CheckRun`, a check-runs route, and a PR-head
route for `pr view <n> --json headRefOid`. Add `TestAllowanceAnchorsAtCheckRunStartedAt` covering:
the #1611 timeline (trigger `15:21:16`, check `15:21:59`, spent until `16:21:59`, label URL);
fallback with no check run; a trigger 90 minutes old whose run started 20 minutes ago still counts;
a trigger older than 24 hours or an anchor at exactly one hour is excluded; pending in-progress run;
malformed timestamp and check-run read error exit `1` with no verdict. Update existing pairing tests to
serve empty check-run lists (trigger-time fallback) and add `anchor` expectations where needed.

- [x] **Step 2: Run tests and verify they fail**

Run: `go test ./internal/devtool/coderabbit -run TestAllowance -v`
Expected: FAIL on the new anchor/lookback expectations.

- [x] **Step 3: Wire the resolver and lookback**

In `evaluateAllowance`, compute `now := deps.Clock.Now()`, `scanCutoff := now.Unix() - triggerLookbackSeconds`
with `triggerLookbackSeconds = 24 * 60 * 60`, use `scanCutoff` for `readRecent`, `collectTriggers`, and
`pairChargedTriggers`; pass `now` through `evaluatePullRequestTriggers`. Set `pullRequest` on collected
triggers; set `commit` on charged triggers in `chargePairingEvents` and `chargeReviewedNotice`, and mark
pending results with `pending = true`. Resolve all slots with `resolveSlotAnchors`, keep anchors in
`(now - 3600s, now]`, then sort by `anchor` in `allowanceFromTriggers` and compute `until = anchor + 1h`.
Wrap resolver failures as `cannot resolve check runs: %w` (or the head-read diagnostic) behind exit `1`.

- [x] **Step 4: Update request tests and the fake CLI script tests**

Add a `request-coderabbit` case where the author's charged check-run anchor makes the pool spent until the
check-run start plus an hour. Extend the shell-script fake `gh` to answer the check-runs route and assert
the same verdict line/status. Run:
`go test ./internal/devtool/coderabbit ./cmd/devtool -run 'TestAllowance|TestRequestCoderabbit|TestCoderabbitAllowance' -v`
and `go test ./test/scripts -run 'TestCoderabbitAllowance|TestRequestCoderabbit' -v`
Expected: PASS.

- [x] **Step 5: Update help, script header, brain docs, and changelog**

Change `cmd/devtool` help and `scripts/request-coderabbit-review.sh` header from trigger-time to matching
CodeRabbit check-run `started_at` with trigger-time fallback and 24-hour lookback. Update
`.operator-shared/guides/ai-code-review.md` (Order and budget, CodeRabbit OSS plan limits) and
`.operator-shared/research/coderabbit-oss-plan-limits.md` with the same rule. Add
`changelog.d/<PR>.fixed.md`; update the help-text assertion in `cmd/devtool/coderabbit_allowance_test.go`.

- [x] **Step 6: Run formatting, lint, and docs checks**

Run: `make fmt && make lint-changed && make check-docs`
Expected: all report PASS.

- [x] **Step 7: Commit**

```bash
git add internal/devtool/coderabbit cmd/devtool scripts/request-coderabbit-review.sh test/scripts \
  .operator-shared/guides/ai-code-review.md .operator-shared/research/coderabbit-oss-plan-limits.md \
  changelog.d
git commit -m "feat(devtool): anchor CodeRabbit allowance at review start"
```

## Risks

- CodeRabbit documents the check appearing when review work starts, not that the PR allowance hour is
  anchored there (only the IDE docs say a review counts for one hour after it starts). A later anchor than the
  real debit is conservative: the tool may report `spent` for the queue delay, not `free` too early.
- Check runs can be absent when review progress is off or a commit-status fallback was used; those paths
  silently keep trigger-time anchoring. A failed or refused check-run read fails closed with exit 1.
- GitHub's no-review check titles are display strings. The list is centralized in `prreview` and covered by
  tests, but a new title can fall through as a started run until added.
- The 24-hour lookback pages more issue events and comments than the one-hour scan, and each distinct reviewed
  commit or pending PR head adds a check-runs request. The budget stays small for this repo; caching per
  commit avoids repeats.
- A review starting more than 24 hours after its trigger is not discovered; a later start could hold an
  unmodelled slot. CodeRabbit's queue would have to fail that long for this to matter.
