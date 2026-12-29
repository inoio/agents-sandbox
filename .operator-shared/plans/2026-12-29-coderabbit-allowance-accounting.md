---
description: 'Fix design for CodeRabbit hourly allowance accounting: pool per PR author, charge only requests that produced a review, and scope coderabbit-allowance/request-coderabbit to the target PR author.'
read_if: 'Changing internal/devtool/coderabbit (Allowance, collectTriggers, request-coderabbit), scripts/request-coderabbit-review.sh, or the allowance wording in guides/ai-code-review.md.'
---

# CodeRabbit allowance accounting

Observed on 2026-12-29 from #1566, #1508, #1561, #1593, #1594, #1601, and #1607.

## Problem

`scripts/devtool.sh coderabbit-allowance` reports spent when CodeRabbit still has a slot. It counts
every `@coderabbitai review`/`@coderabbitai full review` comment and `review-ready` label add by the
`gh` login in the last hour on any PR as one spent slot.

Two assumptions are wrong:

1. **The pool belongs to the PR author, not the requester.** The 09:56:07 `review-ready` label add
   by `neurolabs` on #1566 (author `Beehtrix`) produced the 10:08:29 review, which reported
   `1 remain` for Beehtrix. At 10:41:52 a review on #1508 (`neurolabs`'s own PR), requested by
   `neurolabs` at 10:30:09, still reported `1 remain`; the 10:08 review had not consumed
   `neurolabs`'s pool. Every later `neurolabs` review availability line matches the requests on
   `neurolabs`-authored PRs within a rolling hour from the request, e.g. 11:07:24 `0 remain`
   (10:30:09 and 10:56:32), 11:42:53 `0 remain` (10:56:32 and 11:30:27), 12:05:07 `0 remain`
   (11:30:27 and 11:56:50). The 15:16:40 comment on #1508 started a review while the tool reported
   spent until 15:58:20 from #1566 comments.

2. **A request that produces no review does not spend a slot.** On #1566, `neurolabs` commented
   `@coderabbitai review` at 14:23:22, commit `f46afa90` was pushed at 14:39:13, and
   `neurolabs` commented again at 14:58:20. One review landed at 15:08:35 and reported
   `1 remain`. The 14:23:22 request was invalidated by the head move and charged nothing; the
   14:58:20 request consumed one slot. The tool counted both.

## Decisions

- **Pool owner is the PR author.** Triggers on any PR authored by the pool owner count against that
  owner's two-per-hour window, regardless of who posted them. Triggers on PRs by another author do
  not affect the owner's pool.
- **Charge only review-producing requests.** A trigger is charged only when a CodeRabbit review
  runs for it. A rate-limit or skip notice, a "base or head changed" or "Already reviewed" reply,
  or a head/base move between trigger and review costs nothing.
- **Window anchored at the charged trigger**, not at the review report: it expires one hour after
  the trigger. This matches the observed `remain` lines above.
- **A request whose review has not landed yet is charged** until a head/base move, a no-review
  notice, or a review resolves it. This keeps a second request from being sent while the first is
  pending. A pending request cleared by a head/base move stops counting.
- **`coderabbit-allowance [PR_NUMBER]`** evaluates the named PR's author pool when given a PR, and
  the `gh` login's own pool otherwise. `request-coderabbit <PR>` evaluates that PR's author pool.
- **Existing trigger syntax is unchanged**: `prreview.IsCodeRabbitTrigger` (outside code) for
  comments, and a `labeled` event for `review-ready`. Trigger actor is no longer filtered.

## Review and trigger pairing

For each PR authored by the pool owner, walk its events in order:

| Event | Effect |
|---|---|
| Trigger (comment outside code, or `review-ready` label add) | Adds a pending request at its timestamp with the current head. |
| Head change (commit or force push) with a new head sha | Moves active pending requests with a known head into a cleared-by-move pool keyed by head and updates the current head; they no longer count as pending. `committed` takes the new head from `sha`, `head_ref_force_pushed` from `commit_id`. Event time is `created_at` when present, otherwise the commit's `committer.date` (not `author.date`, which a cherry-pick or rebase keeps old). Timeline moves are read across the whole timeline so an older head move still establishes the current head. |
| Base change or head change without a head sha | Discards active pending requests permanently. |
| No-review notice (rate-limit/skip notice, "head/base changed", "Already reviewed") | Clears active pending requests without a charge; leaves the cleared-by-move pool alone unless a later review matches it. |
| CodeRabbit review run with commit C | Charges the latest request whose head matches C (trigger head empty, C empty, or equal). Searches active pending first; a match there discards the remaining pending (coalescing). Otherwise charges a matching cleared-by-move request without disturbing active pending. No match leaves pending untouched and the review is ignored. |
| Summary comment carrying both a completed review C and a later no-review notice | The notice answers the newest active pending request. The review charges the latest matching candidate among active pending and the cleared-by-move pool, excluding the newest active pending when another matching candidate exists: pending [A, B] on one head charges A and clears both; cleared A on an old head plus pending B on a new head charges A and clears B; a single pending [A] charges A; no match clears pending without a charge. |

A **review run** is a CodeRabbit review object with a non-empty body or `APPROVED` state, or — only
when no such review object exists for the commit — a generated summary comment with a reviewed
`final_review_risk_coverage` marker naming it (`prreview.CodeRabbitSummaryCommit`). Empty-bodied
`COMMENTED` reviews are thread replies, not runs. One run's review object and summary comment count
once. A generated summary comment is not a run when allowance classifies it as a no-review notice:
`prreview.CodeRabbitNoticeKind` classifies rate-limit and too-many-files notices, while
allowance's `codeRabbitNoReviewNotice` adds skip and prose notices, matched on
`prreview.OutsideCode(body)` so notice wording inside code does not count. A summary comment can
still evidence a completed run when it also carries a notice: allowance reads the reviewed commit
through `prreview.CodeRabbitReviewedCommit`, which ignores notice markers, so a reviewed summary
later edited into a rate-limit notice keeps its completed-review evidence. Summary review events
keep the comment's updated timestamp (`created_at` is when the summary comment was first created,
not when the review ran).

At evaluation time, charged triggers in `(now-3600s, now]` fill the two slots; pending triggers
still count at their own timestamps. Fewer than two means `free`; otherwise `spent until` is the
older blocking charged trigger plus one hour, and the URL names that trigger (comment URL, or PR URL
for a label add).

Unverified: whether two triggers on the same unchanged head both charge when CodeRabbit answers
both rather than coalescing. The rule charges one (the latest before the review); a later observed
`remain` drop for this case would revise the pairing.

## Interfaces

- `coderabbit.Allowance(ctx, deps, stdout, stderr)` keeps its result/exit contract (`0` free,
  `3` spent, `1` read failure) and evaluates the `gh` login's pool. A sibling
  `AllowanceForPullRequest(ctx, pullRequest int, deps, stdout, stderr)` evaluates the PR author's
  pool by reading the PR's author; `Request` uses it after its preflight read, and the CLI uses it
  for an optional `PR_NUMBER`.
- `cmd/devtool` parses an optional `PR_NUMBER` for `coderabbit-allowance` and updates its help.
- `request-coderabbit`'s preflight read adds `author` to `--json changedFiles,labels,author`.
- Read failures (PR, its author, listings, timestamps) keep exit `1` with the existing diagnostic
  form; no partial verdict is printed.

## Tests

`internal/devtool/coderabbit/allowance_test.go` covers with fake listings and a fixed clock:

1. Another actor's trigger on the login's PR charges the login's pool (the #1566 09:56 label).
2. The login's trigger on another author's PR does not charge the login's pool (the #1566 14:23 and
   14:58 comments); checking that PR charges its author.
3. Trigger → head move → trigger → one review charges only the second trigger (`1 remain` for the
   #1566 sequence).
4. Two triggers on the same head before one review charge one.
5. A review object plus its summary coverage comment count once; a summary-only reviewed run
   counts once. A summary comment whose reviewed coverage marker is later updated with a
   rate-limit notice keeps its completed-review evidence, charging the matching trigger by head:
   same-head pending [A, B] charges A, cleared A on an old head plus pending B on a new head
   charges A, and a single pending trigger charges A, while a normal notice without review
   evidence still clears active pending triggers.
6. Empty-bodied `COMMENTED` reviews, rate-limit notices, skip notices, and "Already reviewed"
   replies neither charge nor keep a pending request. Notice wording inside fenced code does not
   clear pending triggers.
7. A pending trigger counts until its head moves, a notice arrives, or a matching review clears it;
   a pending trigger cleared by a head move does not count. Head moves use `created_at` for
   force-push/retarget events and `committer.date` for `committed` events; a cherry-picked
   commit's old author date does not hide a recent committer date.
8. Expiry is charged-trigger time plus one hour, strictly excluding the cutoff, and `spent until`
   names the older of the two blocking triggers.
9. No-review runs with no preceding trigger, or for an unmatched commit, are ignored without
   clearing newer pending triggers. A review object for a cleared old head charges that cleared
   trigger and leaves newer-head pending triggers alone.

Equal-timestamp events sort deterministically by kind (trigger, move, notice, review, combined
reviewed notice).

`internal/devtool/coderabbit/request_test.go` covers `request-coderabbit` evaluating the target
PR's author pool. `cmd/devtool` tests cover the optional `PR_NUMBER` parse and help.

## Docs and PR cut

- Update `.operator-shared/guides/ai-code-review.md` (order and budget, automated top-up) and the
  observed-allowance wording in `.operator-shared/research/coderabbit-oss-plan-limits.md`.
- Update `cmd/devtool` help for `coderabbit-allowance` and `request-coderabbit`, and any
  `scripts/request-coderabbit-review.sh` header wording that says "this account".

One PR (M): allowance pairing and pool scoping in `internal/devtool/coderabbit/allowance.go`,
optional PR argument and `request-coderabbit` author preflight, tests, docs, changelog fragment.
No user-facing launcher behavior changes.

## Implementation plan

### Task 1: Allowance accounting model

**Files:** `internal/devtool/coderabbit/allowance.go`, `internal/devtool/coderabbit/allowance_test.go`

- [x] Extend `fakeCoderabbitGH` for per-PR author, comments, reviews, and timeline reads; add review,
      summary, notice, move, and trigger helpers.
- [x] Write failing tests for the nine cases above and the read-error paths; run
      `go test ./internal/devtool/coderabbit -run TestAllowance` and watch them fail.
- [x] Rework `evaluateAllowance`: discover triggers from recent repo comments/events (any non-CodeRabbit
      actor), read the PR author, keep owner PRs, read their comments/reviews/timeline, pair events, and
      sum charged triggers. Add `AllowanceForPullRequest` and share verdict printing.
- [x] Run `go test ./internal/devtool/coderabbit` and `make lint-changed`/`make fmt` as edits settle.

### Task 2: Request, CLI, docs

**Files:** `internal/devtool/coderabbit/request.go`, `request_test.go`,
`cmd/devtool/coderabbit_allowance.go`, `cmd/devtool/coderabbit_allowance_test.go`,
`cmd/devtool/main.go`, `cmd/devtool/main_test.go`, `.operator-shared/guides/ai-code-review.md`,
`.operator-shared/research/coderabbit-oss-plan-limits.md`, `scripts/request-coderabbit-review.sh`,
`changelog.d/<PR>.fixed.md`

- [x] Write failing request tests for the PR author preflight and author-pool allowance call, and CLI
      tests for one optional PR number and its help text.
- [x] Add `author` to the request preflight JSON, require it, and pass that author to the allowance
      check; wire `coderabbit-allowance [PR_NUMBER]` to `AllowanceForPullRequest`.
- [x] Update the two brain docs and script header; add the changelog fragment once the PR number exists.
- [x] Run `make fmt`, `make check`, then finalize the branch to a PR.
