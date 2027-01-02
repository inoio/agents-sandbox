---
description: 'This repo''s review procedure: accepted sources, request order and budget, recording steps, reviewer-round mechanics, behaviour-flip rules, and CodeRabbit limits/config; the gate contract is in specs/ci/review-gate.md.'
read_if: 'Obtaining, recording, or checking a review before landing a PR; changing the reviewer setup or requesting a round; scheduling or tuning scripts/devtool.sh request-coderabbit-review; reviewing a PR that changes a stated behaviour, which needs the retired wording swept and the case list enumerated from the code.'
---

# AI code review

Two hosted AI reviewers run on this repo, and the delegated reviewer covers the rounds: CodeRabbit and
Greptile (hosted), and the maintainer-run delegated review - a `reviewer-senior` round at the head plus one
Spec-completeness pass for a fix round, or the `correctness-review` skill for a whole-branch review. Reviews
are advisory in substance - they comment, they do not approve - and `scripts/devtool.sh pr-review-gate` makes one
required in fact before a non-trivial pull request enters the merge queue.

## Sources

| source | artifact | how to start it | bound |
|---|---|---|---|
| CodeRabbit | a review object with `commit_id` set, or its generated summary issue comment with a reviewed `final_review_risk_coverage` marker naming the covered commit | add the `review-ready` label, or comment `@coderabbitai review` | 2 reviews per PR author per hour in this repository |
| Greptile | one issue comment (`<!-- greptile_summary -->`, a confidence score, and the reviewed commit in its footer), sometimes beside an empty review object; the comment is the evidence | comment `@greptileai` | billable per run; a monthly cap in practice |
| delegated | a review object the loop posts with a `review-record` marker | one `reviewer-senior` round at the head (or `correctness-review` for a whole-branch review), plus one Spec-completeness pass on `reviewer` | none |
| human | a review object from a trusted recorder other than the gate runner | - | none |

A human review counts as it stands and satisfies every clause, including the hosted one: a person with
write access read the change. A bot account (`user.type == Bot`, or a `[bot]` login) and an account whose
repository permission is below write do not count: a claim the gate accepts has to come from an account
that could push the change itself. Membership and outside-collaborator status are not the test - both can
be read-only - so the gate reads the permission. The gate-runner exclusion in
[Records](../specs/ci/review-gate.md#records) exists because GitHub records each of the loop's thread replies
as a review by that account.

The delegated review is two dispatches aggregated into one record, and what the record asserts depends on
which one ran:

- **A fix round** is one reviewer-subagent round at the head the record names - `reviewer-senior` reading
  the diff at that commit - plus one Spec-completeness pass on `reviewer` answering "does the diff implement
  what the issue or spec asked, and is anything here unasked-for". The two dispatches are aggregated into the
  one `source=delegated` record posted at that head.
- **A whole-branch review** is `.agents/skills/correctness-review/`: defects at a distance - cross-component
  breakage, invariant bypasses, tests that do not assert, prose that overstates - against sixteen rule
  families, reporting P1/P2 findings with the trigger and the paths traced. It still pairs with the
  Spec-completeness pass, and it is the variant used when the PR is reviewed as a whole rather than after a
  round of fixes.

Standards stays out of the gate: `make check`, lint, and the required checks cover what is mechanically
enforceable, and the remaining smell baseline is judgement a hosted reviewer covers when it runs. If a
delegated round already reviewed the head the gate evaluates, its output is the record - no second run.

The repo docs name a `reviewer-large` subagent; this harness offers `reviewer-senior`. They are the same
role; use `reviewer-senior`.

## Order and budget

- **Mix hosted and non-hosted rounds; never wait idle for a hosted window on an ordinary PR.** The
  delegated reviewer is unbounded, sees the specs, consumes no hosted allowance, and is an accepted
  source. Use it for fix rounds and whenever both hosted options are unavailable; post its
  `review-record` at the head, and an ordinary PR passes the gate on that record alone instead of waiting
  for CodeRabbit.
- **Hosted rounds are budgeted.** This repository's tier allows two CodeRabbit reviews per PR author per
  hour. Each charged trigger is anchored at the matching CodeRabbit check run's `started_at`, falling back
  to the trigger time when no check run is available, so a third request inside the hour only earns a
  rate-limit notice. A request that produces no review (a head/base move, a rate-limit or skip notice, or a
  coalesced repeat) spends no slot; a request whose review has not landed yet still counts as pending until a
  review, move, or notice resolves it.
  Before requesting, run `scripts/devtool.sh request-coderabbit <PR>`: it reads the PR's changed-file count and
  author, refuses above the concrete **≤100 files before requesting CodeRabbit** limit (exit 4), runs
  `scripts/devtool.sh coderabbit-allowance <PR>` (or without a PR for the gh account's own pool; it looks
  back 24 hours for triggers on the author's PRs - anyone's review comments, or `review-ready` label adds the
  `.coderabbit.yaml` label path accepts - counts pending triggers and those a CodeRabbit review ran for,
  anchors charged triggers at the matching check run's start, and reports `free` when fewer than two stand, or
  `spent until <time>` naming the trigger whose expiry opens the next slot, exit 3), and only when both pass
  posts the request.
  On a non-trivial PR that has been pushed and whose non-hosted review rounds leave no major feedback it
  adds the `review-ready` label so CodeRabbit picks up the hosted review automatically; a trivial PR
  needs no review and gets no label. It comments `@coderabbitai review` instead when the label is already
  present, and `--comment` forces that for a label-excluded PR (such as a `release/*` backport) or an
  explicit re-request. When both slots are spent or the PR has more than 100 files, request Greptile
  with `@greptileai` if this PR has not used its once-per-batch Greptile round yet and no Greptile
  summary at the current head exists; otherwise run a delegated round. Alternate CodeRabbit and Greptile
  across PRs and rounds when both are available. If CodeRabbit's reply is a rate-limit notice - "rate
  limited by coderabbit.ai", "Next included review available in N minutes" - or a `Too many files!` skip,
  request Greptile or run a delegated round instead of waiting out the window; adopt Greptile's summary
  when it lands. CodeRabbit posts either notice by editing its summary in place, so a comment counts from
  its latest update, not from when it first appeared; `scripts/devtool.sh wait-for-review` fails a
  rate-limited round (exit 4) or a too-many-files skip (exit 6) instead of timing it out. Its verdict and
  timeout behavior are in [Enforcement](../specs/ci/review-gate.md#enforcement).
- **Greptile at most once per PR per batch**, and not at all when a Greptile summary at the current head
  already exists. Keep that one round for the final head of a high-risk PR when CodeRabbit is rate-limited
  and the content will still change.
- **High-risk PRs still need one hosted review at the final content.** Clause 4 of the gate requires
  CodeRabbit, Greptile, or a human covering the content you report ready. Delegated rounds can converge
  intermediate fixes between hosted rounds, but they do not satisfy clause 4; if both hosted options are
  unavailable, report the PR blocked on a hosted review and the next CodeRabbit window (or a human review)
  instead of spinning.
- **Never request while a review is running**, and settle the head first: see [Review rounds](#review-rounds).
- **One trigger path per decision.** The loop requests reviews and posts records; subagents neither request
  nor record. `scripts/devtool.sh request-coderabbit-review` is the scheduled top-up below.

### Automated top-up

`scripts/devtool.sh request-coderabbit-review` fills a free CodeRabbit hourly slot with one review on a PR that
has none at its head. It asks `scripts/devtool.sh coderabbit-allowance` (the gh account's own PR pool) first: when both slots are spent, the default
mode idles until the reported reset time, re-checks the allowance, and then runs one pass. `--once` returns
a nothing line immediately instead of idling (use it from cron so ticks cannot pile up sleeping processes).
`--continuous` repeats the pass every 5 minutes after each completed pass, including one that found nothing;
a spent allowance still waits for its reset first. It cannot be combined with `--once`, `--dry-run`, or `--list`.
Each pass selects at most one open, non-draft PR with no CodeRabbit review at its exact head commit
(the record shapes are in [the review gate](../specs/ci/review-gate.md#records), with the summary markers
outside fences and active skip or rate-limit notices excluded). It mirrors
`.coderabbit.yaml`'s author rules and adds its own base eligibility: it skips PRs not authored by the
gh account, bot authors, bases outside `main`/`release/*` unless the base is another open PR's head
branch (a stack member, manual or native),
PRs in the merge queue or with auto-merge set (including a stack member queued at or above the
PR or a stack auto-merge covering the PR), `review-churn` PRs,
PRs over 100 changed files, trivial changes, heads newer than the settle window (default 900s), pending
CodeRabbit checks, and triggers from any account newer than max(head, now-3600s), ignoring code blocks and
CodeRabbit's own comments; an older trigger stays retryable. Preference is labelled PRs, then the
highest preference score (lower stack depth, functional changes, semantic changes since the last
review, larger diff since the last review), then oldest head, then lowest PR number; `--list` shows
each score's breakdown. A stacked PR with a prior review, or a PR whose base changed since the last
review, keeps the since-review semantic and diff components neutral because its review-time base
cannot be reconstructed; compare, timeline, and secondary-classification read failures degrade the
affected components to neutral without blocking a request, and a per-file line comparison over
1,000,000 cells contributes zero changed lines for that file. It labels every unlabelled candidate `review-ready`, comments
`@coderabbitai review` on an already-labelled PR, and re-reads the head and landing state
before writing; a PR that becomes queued, auto-merged, merged, or closed in between prints a nothing
line and exits 0.
`--dry-run` previews the action without writing and never waits out a spent allowance; `--list` prints
every eligible PR in selection order without checking the allowance or writing.
`REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS` tunes the settle window.

Run it from cron as the maintainer's `gh` login (the command selects PRs authored by that login, while the
allowance pool is each PR author's; `github-actions[bot]` is ignored by `.coderabbit.yaml`'s
`ignore_usernames` for label triggers), for example:

```cron
*/10 * * * * cd /path/to/agents-sandbox && scripts/devtool.sh request-coderabbit-review --once
```

Without `--once` the same command can run as a single background process that sleeps through a spent
window and fires when it opens. Add `--continuous` to keep rechecking every 5 minutes after each pass.

The loop remains free to request directly while a slot is free (for example before the next sweep
tick, or when the label path is excluded); the sweep only spends an allowance that would otherwise go idle.

## Records

What counts as a record, the truth of a marker, and the freshness rule are the contract in
[the review gate](../specs/ci/review-gate.md#records) and its
[Freshness](../specs/ci/review-gate.md#freshness). The procedure around recording:

- **Greptile** - wait for and adopt the summary with `scripts/devtool.sh wait-for-greptile <n> <sha> [--record]`
  (or `--body-file <file>` to capture its body first): Greptile edits its existing
  `<!-- greptile_summary -->` comment in place, so the waiter matches the footer's full 40-character
  reviewed commit, prints the confidence score and findings, and builds the adoption body. `--record`
  posts it through `scripts/devtool.sh pr-review-record <n> greptile <sha> --body-file <file>`.
- **Delegated** - post the aggregated report with
  `scripts/devtool.sh pr-review-record <n> delegated <sha> --body-file <file>`, immediately after the round,
  with the head unchanged.

The head to record against is the one GitHub reports, not the branch you just pushed: `headRefOid` can lag
a push by a minute or more,
measured on #1186. Confirm `gh pr view <n> --json headRefOid` equals the pushed commit immediately before
posting an adoption or a `review-record`; otherwise the review attaches to the previous head and the
marker's `sha` cannot match, so the record counts for nothing. A moved head means asking the reviewer
again, never adopting a stale report.

## The gate

The clauses, the trivial/high-risk definitions, and the verdict line and exit codes are in
[the review gate](../specs/ci/review-gate.md#the-gate); the script and waiter behavior is in its
[Enforcement](../specs/ci/review-gate.md#enforcement). Run `scripts/devtool.sh pr-review-gate <n> [<sha>]`
directly, or let `scripts/devtool.sh enqueue-pr` call it as the preflight.

## Pre-push vs gate reviews

An implementer's own review round is authoring, not a gate record. It runs before the push (superpowers'
`requesting-code-review` is the general instruction) and shapes the commit; its findings then change the
content it reviewed, so it cannot certify the pushed head. Nothing is posted for it.

Before that push, commit all changes intended for the push, then resolve the PR's base repository and branch once
from `gh pr view <n> --json url,baseRefName` (the PR URL names the base repository, and for a stacked or release PR
the branch is not `main`), match the `<owner>/<repo>` from the PR URL against a `git remote -v` URL, and fetch the
branch into that remote's tracking ref with `scripts/fetch-base.sh <remote> <base-branch>` and pin the fetched commit:
`base_ref="$(scripts/fetch-base.sh <remote> <base-branch>)"` then `base="$(git rev-parse "$base_ref^{commit}")"`
(the fetch runs with hooks disabled and automatic maintenance suppressed), so both checks evaluate the same
snapshot even if another fetch moves the tracking ref. Pass the pinned commit quoted to
`scripts/check-base-merge.sh "$base"` (rerun the check if HEAD changes) and
`make coverage-patch PKGS=./... BASE="$base"` once at the final head (clear any exported scoped `PKGS`, which would
narrow the profile and hide uncovered added lines); while iterating, `make coverage-patch-changed BASE="$base"` runs
only the changed Go packages
(falling back to `./...` for `go.mod`, `go.sum`, or `.golangci.yml` changes, and failing before running the suite when
the base cannot be resolved) and exits immediately when none changed.
The scripts normalize an unprefixed `<base>` to `origin/<base>` and fetch `origin`
(resolving a symbolic remote-tracking base such as `origin/HEAD` to its target branch and using the fully qualified
tracking ref `fetch-base.sh` prints, so a colliding tag or local branch cannot shadow it), but use a full commit SHA
or an explicit non-origin ref as given without fetching it, so fetch the base remote first. `check-base-merge.sh`
catches conflicts and runs `make compile-all` on the merged tree; when HEAD already contains the base it exits
without compiling, so run `make compile-all` separately when you need a fresh-base compile check. A passing trial merge
needs no branch merge: leave HEAD untouched and push; act only on a reported conflict or compile failure, since the
merge queue integrates the base. Run these checks only in a checkout whose working tree, Makefile, and Git
configuration you trust: the Git commands honor
repository-local configuration, and that default compile command executes the merged tree's Makefile and build
scripts with your host account's authority. Every uncovered
added line is a finding under `specs/testing/test-coverage.md`; `coverage-patch` evaluates `BASE...HEAD` against the
working-tree profile and config, matches renames instead of treating them as new code, so commit Go, `.codecov.yml`,
and `go.mod` changes first; it rejects uncommitted changes to them, including ignored matches, on a clean probe that
does not write the index and isolates hooks, fsmonitor, and inherited pathspec modes.

The one bridge: when that last pass reviewed exactly the commit that gets pushed, its report may be
posted as the delegated record. Otherwise the gate asks for a review of the pushed head.

Rounds inside `handle-pr-feedback` follow the hosted/delegated mix above. The gate decides whether the
PR has enough: a delegated record at content is enough for an ordinary PR, while a high-risk PR also
needs a hosted review at content; `scripts/devtool.sh enqueue-pr` refuses the rest.

## Review rounds

Automatic review is off: `reviews.auto_review` sets `enabled: false` with `labels: ["review-ready"]`, so
adding that label starts one review, and `auto_incremental_review: false` keeps a later push from
spending another. Comment `@coderabbitai review` to start a round by hand, including the re-review after
a push. The label path accepts every base branch, so labelling a stacked pull request starts its review;
it still honours `ignore_usernames`: a `release/*` backport pull
request from `github-actions[bot]` is excluded by `ignore_usernames`, so labelling it does nothing and it
needs an explicit request. The allowance these switches bound is documented under
[CodeRabbit OSS plan limits](#coderabbit-oss-plan-limits).

A review request is bound to the head it was issued on. Pushing, retargeting the base, or updating the
branch between the comment and the run makes CodeRabbit answer *"Pull request base or head changed"* and
post no review at all. Retarget and update first, then ask once; don't push while a review is running.
A stacked upper PR is the exception: keep its base on the lower PR until that PR merges, because
retargeting early puts the lower PR's changelog fragment in its diff and the required `changelog` check
rejects the slug. After the lower merges, retarget and update the upper PR so its checks rerun against
the narrower diff (mechanics: [the GitHub workflow](github-workflow.md)).

A pull request's head also freezes when it merges. The merge records the head it saw, so a push that lands
after it reaches the branch but is orphaned: the merged PR takes no further round and carries no further
record, and the fix needs its own pull request. Check `gh pr view <n> --json state` before pushing a fix
round - #1186 merged at `2b3c31ed` while a round-5 fix was in progress, and the later push became a
separate PR. The two head hazards differ: this one belongs to a merged PR, whose head can no longer move,
while [the record guidance](#records) covers a still-open PR whose `headRefOid` lags the push.

CodeRabbit reviews incrementally, and a round lands as `COMMENTED` comments: no approval, no change
request. Reply on each addressed thread with the commit or test that closes it and resolve it, so the
next round starts clean. An unresolved thread is clause 3 of the gate: a non-trivial PR is refused while
one stands, so an addressed finding that is neither fixed nor deferred keeps the PR out of the queue. A
`CHANGES_REQUESTED` can now only come from a human reviewer or another bot, and is cleared by an explicit
approving review or a dismissal from someone authorized to dismiss it. `scripts/devtool.sh enqueue-pr` refuses an
observed `CHANGES_REQUESTED`.

**Reading CodeRabbit's status.** The review signal and the `pr-review-state` parsing of
`review_body.findings`, `review_body.failed_pre_merge_checks`, and `--attention` are in
[the review gate](../specs/ci/review-gate.md#records) and its
[Enforcement](../specs/ci/review-gate.md#enforcement). A skipped pre-merge row is not a finding; a failed
one is a real finding. A push never starts a review (`auto_incremental_review: false`), so request
`@coderabbitai review` once the head has settled, and treat the empty-bodied `COMMENTED` review it posts
while answering a thread as a reply, not as that round arriving.

Disabling the decision does not remove decisions already posted. On an open pull request still showing a
`CHANGES_REQUESTED` from `coderabbitai[bot]`, find the review id and dismiss it once with write access:

```console
gh api repos/inoio/agents-sandbox/pulls/<pr>/reviews \
  --jq '.[] | select(.user.login == "coderabbitai[bot]" and .state == "CHANGES_REQUESTED") | .id'
gh api --method PUT repos/inoio/agents-sandbox/pulls/<pr>/reviews/<review-id>/dismissals \
  -f message='Superseded: CodeRabbit is advisory'
```

Greptile and human reviewers answer a re-request with a decision, so request theirs again after the
fixes.

`scripts/devtool.sh pr-review-state` snapshots the same state to a file for a briefing; its columns,
`--attention`, `--mine`, `--search`, `--no-gate`, and the `checks` array are specified in
[Enforcement](../specs/ci/review-gate.md#enforcement). Read `review_body` and `--attention` before reporting
a round done. The `checks` array does not classify required versus advisory, so `scripts/devtool.sh enqueue-pr`
and `scripts/devtool.sh wait-for-checks` — which resolve the base branch's effective ruleset contexts and treat
unreported required contexts as pending — are the authoritative merge preflight. Required-check settlement does not
cover the advisory `codecov/patch` result or the mutation sweep; `pr-review-gate` prints a fail-open warning
when `codecov/patch` at the head is failing, pending, or missing, and `make check-branch-changes` prints a
`make coverage-patch` reminder after a passing selection, so inspect both for the head as
`handle-pr-feedback` describes. Wait for mergeability with
`scripts/devtool.sh wait-for-checks <n> <sha> --required` while the 20-35 minute advisory mutation sweep
runs, then inspect the sweep separately; do not hold mergeability on that advisory job.

CodeRabbit pauses itself in two ways. A commit-limit pause posts "Reviews paused"; comment
`@coderabbitai resume` to continue. A re-request on an already-reviewed head answers "Already reviewed the
last commit. Use `@coderabbitai full review`", so comment `@coderabbitai full review` to force a full pass
(the incremental re-request will not run). CodeRabbit allows two reviews per PR author per hour in this
repository (see the plan limits below), and a burst of pushes spends both slots; a review that never
arrives because both slots are spent is not a head mismatch. A standing `CHANGES_REQUESTED` still clears
only by an approving review or a dismissal, whichever of these recovers the review.

## Behaviour flips

A pull request that changes a stated behaviour makes every description of the old behaviour false, and the
claims it invalidates usually sit in files the diff does not touch. Two rules belong to the round, not to the
implementation agent:

- **Sweep the retired wording.** `rg -F` the old message and phrasing across `docs/`, `README.md`,
  `.agents/skills/`, `.operator-shared/`, and `changelog.d/` — the error string a removed block printed, "is
  blocked", "unchanged everywhere", a retired key's name — and give every hit a disposition: rewritten, or a reason
  it still holds. A hit in a file the pull request already edits is a finding, not a pre-existing condition.
- **Enumerate from the switch.** Build the new behaviour's case list from the code that implements it (the
  fields it sets, the handler's gates), not from the prose the pull request already carries or the reviewer's
  own summary. An enumeration written from prose inherits its gaps; one written from the switch is exhaustive,
  or the switch is wrong.

## Recurring findings

The churn detection, the simplification bar, and the `continue`/`simplify`/`defer`/`park` verdicts are
the contract in [Review churn](../specs/ci/review-gate.md#review-churn); the `handle-pr-feedback` skill runs it.

## CodeRabbit OSS plan limits

- **PR reviews:** 1-10 per developer per hour, scoped per repository; the tier varies with the
  repository's star count. This repository's applied allowance is 2 per PR author per hour (observed
  23 Dec 2026), within that band; a trigger by anyone on that author's PR consumes the author's pool.
  Rolling window, not a reset quota. The hour is anchored at the matching CodeRabbit check run's
  `started_at`, falling back to the trigger time when no check run is available; discovery looks back
  24 hours so a delayed start still counts. The review notice's "next available" countdown follows the
  request (the label add or the request comment), so the local anchor can lag by the start delay. A
  request a head or base move invalidates, or a rate-limit/skip/coalesced request, spends no slot
  (observed 29 Dec 2026 on #1566).
  Repositories under 10 stars can require a manual trigger (`@coderabbitai review`).
- **Files per PR review:** this repository's observed limit is 100 changed files; `scripts/devtool.sh request-coderabbit`
  enforces ≤100 before posting a request. The plan's published range is 100-300, varying with project
  community and popularity; reviews over 500 selected files are skipped.
- **IDE reviews:** 1 per developer per hour. **CLI reviews:** 3 per developer per hour.
- **PR chat:** 25 messages per developer per hour, in a fixed one-hour window per repository-owning
  account.
- **Security:** the OSS page advertises "Security reviews on pull requests by default", but a Security
  Architecture Review (which `max_security_risk` needs) is documented as Advanced-and-above only, so the
  limit still withholds every approval. Custom recipes and Pre-Merge Checks are available only under the
  public-repository exception (up to 10 each).
- The published adaptive Fair Usage bands cover seat-based plans (Essentials/Team/Advanced/Enterprise),
  not OSS. No star-to-limit mapping is published; the evidence and the observed caps are in
  [the CodeRabbit plan research](../research/coderabbit-oss-plan-limits.md).

### Allowance accounting

`coderabbit-allowance` evaluates a PR author's pool (the gh account's own without a PR argument) from
the last 24 hours of triggers on that author's PRs: any non-CodeRabbit actor's `@coderabbitai review`/`@coderabbitai full review`
comment outside code, or `review-ready` label add on a PR the repository's `.coderabbit.yaml` label path would
answer (read from `DEVTOOL_REPO_ROOT` or the current directory; draft PRs when `auto_review.drafts` is false,
bases other than the repository default branch and not matching any `auto_review.base_branches` regex, and
authors in `auto_review.ignore_usernames` are excluded, while explicit review comments bypass those filters;
a filtered label trigger counts only when paired with a completed CodeRabbit review or anchored to an eligible in-progress review run). Per PR timeline: a trigger adds a pending request carrying
the current head; a head move (`committed` takes `sha`, `head_ref_force_pushed` takes `commit_id`) at
`created_at` or else the commit's `committer.date` (never `author.date`) moves pending requests with a known
head into a cleared-by-move pool keyed by head; a base move or a head move without a sha drops them; a
no-review notice clears active pending; a review run for commit C charges the latest request matching C
(active pending first and discards its remaining pending, else the cleared pool without disturbing active
pending). A review run is a CodeRabbit review object with a non-empty body or `APPROVED` state, or a reviewed
summary comment when no review object covers the commit; one run's object and summary count once. A summary
comment also carrying a notice still evidences its completed review via
`prreview.CodeRabbitReviewedCommit`: the notice answers the newest active pending request and the review
charges the latest matching candidate excluding that newest request when another candidate matches. Pending
requests each count at an unused eligible in-progress head run's `started_at`, matched one-to-one, and otherwise at
their own timestamps. A charged trigger counts from its matching check run's `started_at`, falling back to its
trigger time. Charged triggers in `(now-3600s, now]` fill the two slots, and a spent verdict names the older
blocking trigger and expires one hour after it.

## CodeRabbit configuration

`.coderabbit.yaml` (V2 schema) holds the two risk-instruction blocks, `auto_approvals`, the label-gated
auto-review switch and tone/profile, and the knowledge-base guidelines. Path-scoped guidance is one
Markdown document per area in `.coderabbit/instructions/` (each with `id`, `name`, `paths` front matter);
the directory works with the V2 schema, so there is no `reviews.path_instructions`.

### Constraints that shaped the settings

- **`max_security_risk` is unset and cannot be set on the OSS plan.** Security Architecture Review
  requires CodeRabbit Security (Advanced/Enterprise). Without it the assessment is unavailable on every
  pull request, so the limit would withhold every approval once approvals are enabled.
  `security_risk_instructions` is likewise inert until Advanced.
- **The changelog fragment is not a CodeRabbit instruction or check** - the required `changelog` CI
  check already enforces presence and slug.
- **`auto_approvals` is off, so CodeRabbit posts no review decision.** It comments on findings but never
  requests changes or approves, and with the decision off `@coderabbitai approve` only resolves threads.
  Turning it off stops new change requests; one already posted keeps blocking until it is dismissed
  (above). Branch protection requires no approvals and lists no CodeRabbit check, so its approval bought
  nothing while a change request cost a round; the review gate, not an approval rule, is what makes a
  review matter. If an approval rule is wanted, `enabled: true` with `max_merge_risk: low` approves
  low-risk reviews and holds Moderate and above, and `min_blocking_severity: major` leaves only
  Major/Critical findings blocking (an actionable finding without a severity still blocks).
- **Trust:** with the configuration file in the repo, a trusted same-repo pull request is reviewed with
  its own branch's configuration. To pin every review to the default branch, set the web UI's
  Configuration source to Default branch and turn off Allow configuration changes from trusted PRs.

### The reviewers' provenance

Greptile is conditional on the repo clearing Greptile's OSS bar (50+ stars, OSI license); see
[the Greptile OSS research](../research/greptile-oss-program-alternatives.md). CodeRabbit is configured
in-repo and is free on public repos (Team-tier features, no application).

## Not covered here

The merge queue, the required-check set, and whether a PR needs a human reviewer are in
`specs/ci/ci-pipeline.md`; the reviewer-round orchestration and the churn protocol are in the
`handle-pr-feedback` skill, with the contract in `specs/ci/review-gate.md`.
