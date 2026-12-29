---
description: 'This repo''s review reference: the accepted review sources, request order and budget, the records that count, the enqueue review gate, the reviewer-round mechanics, and the rules for reviewing a behaviour flip.'
read_if: 'Obtaining, recording, or checking a review before landing a PR; a PR refused by scripts/devtool.sh pr-review-gate; changing the reviewer setup or requesting a round; scheduling or tuning scripts/request-coderabbit-review.sh; reviewing a PR that changes a stated behaviour, which needs the retired wording swept and the case list enumerated from the code.'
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
be read-only - so the gate reads the permission. The gate-runner exclusion in [Records](#records) exists
because GitHub records each of the loop's thread replies as a review by that account.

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
  hour, counted from the request, so a third request inside the hour only earns a rate-limit notice. A
  request that produces no review (a head/base move, a rate-limit or skip notice, or a coalesced repeat)
  spends no slot; a request whose review has not landed yet still counts as pending until a review, move, or
  notice resolves it.
  Before requesting, run `scripts/devtool.sh request-coderabbit <PR>`: it reads the PR's changed-file count and
  author, refuses above the concrete **≤100 files before requesting CodeRabbit** limit (exit 4), runs
  `scripts/devtool.sh coderabbit-allowance <PR>` (or without a PR for the gh account's own pool; it counts
  triggers of the last hour on the author's PRs - anyone's comments or label adds - counts pending triggers
  and those a CodeRabbit review ran for, and reports `free` when fewer than two stand, or `spent until <time>` naming
  the trigger whose expiry opens the next slot, exit 3), and only when both pass posts the request.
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
  its latest update, not from when it first appeared, and `scripts/devtool.sh wait-for-review` fails a rate-limited
  round (exit 4) or a too-many-files skip (exit 6) instead of timing it out. That waiter returns 0 as soon
  as the gate reports a review at the head - a `pass (...)`, or a
  `fail (unresolved-threads|hosted-review-required)` whose clause follows a found review - and also when
  the PR passes trivially (`pass (trivial: no code change)`, printed before any review is read), since it
  needs none. It prints the gate's verdict; only a fail carries a `next:` line naming what remains. It
  anchors a round at the newest request comment (`@coderabbitai review` or
  `@coderabbitai full review`) or `review-ready` label add, so a notice from an earlier round on the same
  head is ignored. Its deadline bounds the gate and the whole process tree it spawns, not just its
  sleeping: a blocked `gh` or `git` is ended with the gate, and a child can take about two seconds past
  the deadline (its one-second floor plus its one-second kill grace), so a last poll that ends in a review
  can run about ten seconds past the timeout. Each of the gate's streams is captured to a file the wait
  owns, so a descendant that left the gate's process group cannot hold the caller's read on a pipe; the
  normal path replays stderr once the child is ended, and a canceled wait discards both.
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
  nor record. `scripts/request-coderabbit-review.sh` is the scheduled top-up below.

### Automated top-up

`scripts/request-coderabbit-review.sh` fills a free CodeRabbit hourly slot with one review on a PR that
has none at its head. It asks `scripts/devtool.sh coderabbit-allowance` (the gh account's own PR pool) first: when both slots are spent, the default
mode idles until the reported reset time, re-checks the allowance, and then runs one pass. `--once` returns
a nothing line immediately instead of idling (use it from cron so ticks cannot pile up sleeping processes).
`--continuous` repeats the pass every 5 minutes after each completed pass, including one that found nothing;
a spent allowance still waits for its reset first.
Each pass selects at most one open, non-draft PR with no CodeRabbit review at its exact head commit
(`coderabbitai[bot]` with a non-empty body or `APPROVED`, matching `commit_id`, or its edited summary
comment's standalone `final_review_risk_coverage` marker inside its `final_review_risk_start`/`end` risk
block naming that head as reviewed, when the summary has a standalone `summarize by coderabbit.ai` marker
line, is not an active rate-limit notice, and neither marker is quoted or fenced). It mirrors
`.coderabbit.yaml`'s filters: it skips PRs not authored by the gh account, bot authors, bases outside
`main`/`release/*`, `review-churn` PRs,
PRs over 100 changed files, trivial changes, heads newer than the settle window (default 900s), pending
CodeRabbit checks, and triggers from any account newer than max(head, now-3600s), ignoring code blocks and
CodeRabbit's own comments; an older trigger stays retryable. Preference is labelled PRs, then oldest
head, then lowest PR number. It labels an unlabelled PR `review-ready` (keeping the label path's filters),
comments `@coderabbitai review` on an already-labelled PR, and re-reads the head before writing.
`--dry-run` previews the action without writing and never waits out a spent allowance; `--list` prints
every eligible PR in selection order without checking the allowance or writing.
`REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS` and `REQUEST_CODERABBIT_REVIEW_ALLOWANCE` tune the settle window
and allowance script.

Run it from cron as the maintainer's `gh` login (the script selects PRs authored by that login, while the
allowance pool is each PR author's; `github-actions[bot]` is ignored by `.coderabbit.yaml`'s
`ignore_usernames` for label triggers), for example:

```cron
*/10 * * * * cd /path/to/agents-sandbox && scripts/request-coderabbit-review.sh --once
```

Without `--once` the same script can run as a single background process that sleeps through a spent
window and fires when it opens. Add `--continuous` to keep rechecking every 5 minutes after each pass.

The loop remains free to request directly while a slot is free (for example before the next sweep
tick, or when the label path is excluded); the sweep only spends an allowance that would otherwise go idle.

## Records

A review counts only when it is *at the current content* ([Freshness](#freshness)) and comes from an
accepted source:

- **CodeRabbit** - its review object is the record, with nothing to adopt, when it carries a body or when
  it is an approval. Its generated summary issue comment is also the record when it carries a standalone,
  unquoted summary marker line (`summarize by coderabbit.ai`) and, inside the
  `<!-- final_review_risk_start -->` ... `<!-- final_review_risk_end -->` risk block, a standalone
  `final_review_risk_coverage` marker line outside fenced code with `kind` `reviewed` and a `coveredCommitId`
  naming the reviewed commit. Quoted or fenced markers do not count. A rate-limit notice (generated marker
  line or `Review limit reached` heading) never counts even when it retains an older coverage marker. A
  skip notice (skip marker line, `Review skipped` heading, or `Too many files!` heading) does not count
  while active; a reviewed summary that retains an older closed skip section still counts through the
  reviewed coverage marker in its risk block, whereas an active skip-only comment has no risk block, so an
  injected coverage marker outside one does not count. An
  empty-bodied `COMMENTED` review is not: CodeRabbit
  answers a resolved thread with one, so the gate classifies it as no source and keeps reporting no review
  until a review with a body (or an `APPROVED` review) lands. Under auto-approvals CodeRabbit keeps its
  summary in an issue comment and submits an empty-bodied `APPROVED` review at the head, which is why the
  approval counts.
- **Greptile** - wait for and adopt the summary with `scripts/wait-for-greptile.sh <n> <sha> [--record]`
  (or `--body-file <file>` to capture its body first): Greptile edits its existing
  `<!-- greptile_summary -->` comment in place, so the waiter matches the footer's full 40-character
  reviewed commit, prints the confidence score and findings, and builds the adoption body. `--record`
  posts it through `scripts/devtool.sh pr-review-record <n> greptile <sha> --body-file <file>`, which adds the
  `<!-- review-record source=greptile sha=<sha> -->` marker and refuses a stale head or a pending review.
- **Delegated** - post the aggregated report with
  `scripts/devtool.sh pr-review-record <n> delegated <sha> --body-file <file>`, immediately after the round,
  with the head unchanged. The helper adds the `<!-- review-record source=delegated sha=<sha> -->`
  marker and refuses a stale head or a pending review.
- **Human** - a review by a trusted recorder other than the gate runner counts as it stands.
- **Gate runner** - a `COMMENTED` review by the account the gate runs as, without a valid `review-record`
  marker, is a threaded reply, not a record. Counting it would let the loop review its own work.

A marker counts only as a complete HTML comment **at the start of the body**, with `source` either
`greptile` or `delegated` and a `sha` equal to the review's own `commit_id`, posted by a trusted recorder
(a non-bot account with `write`, `maintain`, or `admin` permission). That makes a reply
that quotes the marker harmless, and it is how "never adopt a stale report" is enforced: an adoption posted
after the head moved carries a `sha` the review's commit no longer matches, so it does not count. The
recorder requirement is what makes the marker evidence: the account asserts a hosted report exists, so it
must be one that could have obtained it; an account that can only comment cannot claim a hosted review for
a high-risk change.

An adoption or record is never posted for any commit but the current head. GitHub sets the review's
`commit_id` itself; the marker's `sha` is the cross-check that catches a head that moved between the
review and the recording. A moved head means asking the reviewer again, never adopting a stale report.

The head to record against is the one GitHub reports, not the branch you just pushed: `headRefOid` can lag
a push by a minute or more, measured on #1186. Confirm `gh pr view <n> --json headRefOid` equals the pushed
commit immediately before posting an adoption or a `review-record`; otherwise the review attaches to the
previous head and the marker's `sha` cannot match, so the record counts for nothing.

### Freshness

- **Fast path:** the record's commit is the head.
- **Otherwise, merge equality:** compare `git merge-tree --write-tree <base> <commit>` with `git
  merge-tree --write-tree <base> <head>`, where `<base>` is the commit `baseRefOid` names - the base
  branch's tip as GitHub has it, resolved once and used for both merges. Equal trees mean both versions of
  the branch merge into the same result, so the review still covers what the PR contributes.

That comparison asks what merging the PR gives, so a base-only merge, a content-preserving rebase, a
retarget after the lower PR merged, a base change to the same file in another hunk, and a head that has not
merged a base which has since moved all keep the review valid. Any commit that changes the PR's own content
invalidates it - a whitespace-only change, a conflict resolution, and the same edit moved to another block
of the file with identical context.

No patch is produced, so diff and apply configuration cannot steer the comparison: an external diff, a
textconv driver, a whitespace mode, a `diff.noprefix` setting, and the directory the gate runs in are all
out of the picture. A branch that no longer merges cleanly with the base reads as a content change and
needs a new review. Renormalization is forced off for the comparison: with `merge.renormalize` on, a clean
filter can rewrite both sides to the same content, and the queue does not renormalize.
`merge-tree --write-tree` needs git 2.38 or newer.

A merge driver still reaches the comparison, because `merge-tree` honours it and a driver can keep one side
or union both. It is the checkout's setting, not the PR's, and git ships drivers (`union`, `binary`) that
need no configuration, so the gate does not model which driver a path can reach: a comparison is refused
when any path it reads sets the `merge` attribute, when `merge.default` is set (even empty, which names
`merge..driver`), or when a driver named `unspecified` is configured - attribute states and driver names
share their spelling, so a safe-list of the harmless ones would reopen the question this rule closes. The
refusal names the setting; the way through is a review at the exact head, which needs no comparison. The paths are the files
that differ from the base in either version rather than the PR's changed files - a path changed in the
reviewed commit and reverted at the head reaches the merge but is absent from the PR's file list - and they
are read from the checkout root, so `diff.relative` cannot hide one.

The reviewed commit must be in the local object database; the gate fetches it by SHA when missing, and
does the same once for the head. Each review is compared in turn, so an older review this checkout cannot
resolve does not hide a later review at the head; the read failure is reported only when no review counted.
A commit or base branch it cannot resolve, or a diff whose command fails, refuses the gate rather than
assuming equality.

## The gate

```console
scripts/devtool.sh pr-review-gate <n> [<sha>]
```

It prints one verdict line and, on a failure, the next action:

```text
review-gate: PR #<n>: pass (<reason>)
review-gate: PR #<n>: fail (<clause>)
review-gate: PR #<n>: next: <action>
```

Exit status is `0` pass, `1` fail, `2` usage. The optional `<sha>` is the revision the caller read:
with it, a pass certifies that revision, and a head the gate reads that differs is refused as
`review-read-failed`, so a caller never pairs its own read with a verdict about another push. The
enqueue preflight omits it and takes the head the gate reads. The script writes nothing to GitHub and
does not change the working tree; it may fetch the reviewed commit or the base branch into the local
object database.

A pull request may be enqueued when all of these hold:

1. no standing `CHANGES_REQUESTED` review decision - `scripts/enqueue-pr.sh` checks this itself, for
   trivial PRs too;
2. it is trivial, or it carries a review at content from an accepted source;
3. it is trivial, or every review thread on it is resolved;
4. it is trivial, or its diff touches no high-risk path, or one of its covering reviews is hosted
   (CodeRabbit, Greptile, or a human). A delegated review is not hosted.

**Trivial** means `ci/classify-changes.sh` prints `code=false` for the PR's changed-file list - the same
definition the CI `changes` gate uses. There is no second definition of "not code".

**High-risk paths** are the ten listed in the gate's `requires_hosted_review` pattern. They are the path
form of `.coderabbit.yaml`'s `merge_risk_instructions`, which is the prose source; update both when the
list changes.

`scripts/enqueue-pr.sh` calls the gate after its review-decision preflight and, unless `--force` skips
the check watch, again after it, and refuses on a non-zero exit with the gate's lines. Both are
preflights, not queue guarantees:
a state change after the read is not covered. A required status check is the documented next step if the
rule must also hold for merges made through the web UI.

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
`scripts/check-base-merge.sh "$base"` (rerun the check if HEAD changes) and `make coverage-patch BASE="$base"`.
The scripts normalize an unprefixed `<base>` to `origin/<base>` and fetch `origin`
(resolving a symbolic remote-tracking base such as `origin/HEAD` to its target branch and using the fully qualified
tracking ref `fetch-base.sh` prints, so a colliding tag or local branch cannot shadow it), but use a full commit SHA
or an explicit non-origin ref as given without fetching it, so fetch the base remote first. `check-base-merge.sh`
catches conflicts and runs `make compile-all` on the merged tree; when HEAD already contains the base it exits
without compiling, so run `make compile-all` separately when you need a fresh-base compile check. Run these checks
only in a checkout whose working tree, Makefile, and Git configuration you trust: the Git commands honor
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
needs a hosted review at content; `enqueue-pr.sh` refuses the rest.

## Review rounds

Automatic review is off: `reviews.auto_review` sets `enabled: false` with `labels: ["review-ready"]`, so
adding that label starts one review, and `auto_incremental_review: false` keeps a later push from
spending another. Comment `@coderabbitai review` to start a round by hand, including the re-review after
a push. The label path still honours `base_branches` and `ignore_usernames`: a `release/*` backport pull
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
approving review or a dismissal from someone authorized to dismiss it. `scripts/enqueue-pr.sh` refuses an
observed `CHANGES_REQUESTED`.

**Reading CodeRabbit's status.** The review signal is its check-run status and the summary comment it posts,
including when the summary lands only as a generated issue comment with a `final_review_risk_coverage` marker
and no review object carries it. The per-check rows it lists under its pre-merge checks (`Check skipped - ...`)
are single checks, not the review: a skipped one is not a finding and does not mean the round failed. A
failed pre-merge check in the review body or a reviewed summary comment's rendered failed-checks table (for
example the Conventional Commits title check) is a real finding: `scripts/devtool.sh pr-review-state` parses the
latest non-empty CodeRabbit review body or reviewed summary comment into `review_body.findings` and
`review_body.failed_pre_merge_checks` and marks the row `--attention`, even when the gate passes. A review
object's prompt block supplies its findings and failed checks, falling back to rendered failed-checks table
rows when the prompt lists no failed check; a summary issue comment has no prompt block, so its
`**Architecture findings**` and `**Retained concerns**` bullets and rendered failed-checks table rows (a
`pre-merge-checks-warning.svg` or `pre-merge-checks-failed` icon cell followed by the check name such as
`Out of Scope Changes check`) supply them instead. A push never starts a review
(`auto_incremental_review: false`), so request `@coderabbitai review` once the head has settled, and treat
the empty-bodied `COMMENTED` review it posts while answering a thread as a reply, not as that round arriving.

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

`scripts/devtool.sh pr-review-state` snapshots the same state to a file for a briefing. Its `checks` array is the
full `statusCheckRollup` set with a derived bucket, and `--attention` flags a check that is neither
`pass` nor `skipping`. It does not classify checks as required or advisory; `scripts/enqueue-pr.sh`'s
`gh pr checks --required` read is the authoritative merge preflight. Its `review_body` field carries the
latest non-empty CodeRabbit review body or reviewed summary issue comment with parsed `findings`,
`failed_pre_merge_checks`, and `at_head` (whether the review is for the snapshot head; a push leaves the older
body in place until the next round). It prefers an at-head review object over an at-head summary comment
(the review object carries the detailed body), then an older review object, then an older summary comment;
the table's
`BODY` column summarizes them, and `--attention` flags a PR whose body has either even when `GATE` passes.
Read them before reporting a round done. Required-check settlement does not cover the advisory
`codecov/patch` result or the mutation sweep; inspect both for the head as `handle-pr-feedback` describes.
Wait for mergeability with `scripts/devtool.sh wait-for-checks <n> <sha> --required` while the 20-35 minute advisory
mutation sweep runs, then inspect the sweep separately; do not hold mergeability on that advisory job.
`--mine --attention` selects the open PRs that need action, and `--search` takes any `gh pr list --search`
query; a discovery that reaches the list limit is refused rather than truncated.

The table's two review columns answer different questions, and reading one for the other is how a briefing
contradicts the gate. `DECISION` is GitHub's `reviewDecision`: on this repo it is `NONE` even when the gate
passes, because CodeRabbit is advisory and no approval rule applies, and `--attention` treats that `NONE` as
no signal rather than as "not approved". `GATE` is what `scripts/devtool.sh pr-review-gate` says - the clause that
decides whether the PR may be enqueued - printed as `pass(<reason>)`, `fail(<clause>)`, or `error` when the
gate printed no verdict; `--attention` flags a `fail` or an `error`, because a gate that could not decide
says nothing about the PR. The gate is asked about the row's own head and, when a push moves that head
between the metadata read and the gate run, the row is re-read (three attempts) so the printed head and
verdict name one revision. The gate is read only for the PRs the user named, because it costs a gate run
per PR; a `--mine`/`--search` row shows `-`, and `--no-gate` asks for the same on named PRs. The snapshot
carries each row's verdict too, so a gate read is never lost between the table and the JSON.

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

When successive rounds return one class of finding on one mechanism, adding another case is the wrong
move: replace the mechanism (delete it, narrow the accepted input to a closed subset, or delegate to the
real parser) or hand the PR to a human. A candidate that only adds a guard, a flag, a config key, or a
test that emulates a foreign tool is not a simplification. The detection, the bar, and the
`continue`/`simplify`/`defer`/`park` verdicts are the review-churn protocol in the
`handle-pr-feedback` skill.

## CodeRabbit OSS plan limits

- **PR reviews:** 1-10 per developer per hour, scoped per repository; the tier varies with the
  repository's star count. This repository's applied allowance is 2 per PR author per hour (observed
  23 Dec 2026), within that band; a trigger by anyone on that author's PR consumes the author's pool.
  Rolling window, not a reset quota, and the hour is counted from the request that produced a review
  (the label add or the request comment), not from the report: the notice's "next available" countdown
  follows the trigger, so schedule the next round from when the review was asked for. A request a head
  or base move invalidates, or a rate-limit/skip/coalesced request, spends no slot (observed 29 Dec
  2026 on #1566).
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
the last hour's triggers on that author's PRs: any non-CodeRabbit actor's `@coderabbitai review`/`@coderabbitai full review`
comment outside code or `review-ready` label add. Per PR timeline: a trigger adds a pending request carrying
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
requests count at their own timestamps until resolved; charged triggers in `(now-3600s, now]` fill the two
slots, and a spent verdict names the older blocking trigger and expires one hour after it.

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
`handle-pr-feedback` skill.
