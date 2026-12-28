---
description: 'The review a non-trivial PR needs before enqueueing (sources, records, freshness, the hosted rule) and the loop''s review-churn protocol (detection, the bar, the verdicts, the park state).'
read_if: 'Changing prreview.Gate or scripts/devtool.sh pr-review-gate or the enqueue preflight; deciding what counts as a review or whether a PR is trivial; parking or simplifying a PR whose rounds keep re-finding one mechanism.'
---

# Review gate and churn protocol

Two contracts for the pull-request feedback loop: what makes a review count before a non-trivial PR may
be enqueued, and what the loop does when its rounds keep re-finding one mechanism. The procedure is in
[the review guide](../../guides/ai-code-review.md) and the `handle-pr-feedback` skill; this file is the
contract those procedures implement.

## Terms

- **Trivial:** `ci/classify-changes.sh` prints `code=false` for the PR's changed-file list. That keeps
  one definition of "not code", already mirrored for the CI gate and the changelog rule; the gate adds
  no fifth copy.
- **Accepted source:** CodeRabbit, Greptile, a delegated review, or a human review.
- **Trusted recorder:** a non-bot account whose repository permission is `write`, `maintain`, or
  `admin`. A marker and a human review are both the author's own claim, so only a trusted recorder may
  make either; CodeRabbit and Greptile are matched by their own logins instead. Membership and
  outside-collaborator status do not qualify on their own: both can be read-only, which is why the
  permission is read from GitHub rather than inferred from `author_association`. The account type is
  checked before the permission, so a bot's marker is not a record even if the bot holds write.
- **Gate runner:** the account the gate's `gh` calls are authenticated as. GitHub records a thread reply
  as a review by the account that posted it, so the runner nearly always has a review on a PR it has
  worked on; those are the loop's own writes, not a reading of the change.
- **Review at content:** the base commit GitHub reports for the pull request merges with the record's
  commit and with the head into the same tree (§Freshness).
- **Hosted source:** CodeRabbit, Greptile, or a human reviewer. A delegated review is not hosted.
- **High-risk paths:** the paths in `internal/devtool/prreview`'s `requiresHostedReview` pattern. They
  are the subset of `.coderabbit.yaml`'s `merge_risk_instructions` that a path can express: the secret,
  network, trust-gate, mount, image-build, self-update, atomicwrite, and state-locking packages. The
  prose source is behavioural and broader - a RootState read-modify-write in another package is high risk
  there and is not detected here - so the pattern tracks it, and does not claim to be its image.

## The gate

A pull request may be enqueued when all of these hold:

1. no standing `CHANGES_REQUESTED` review decision. This is `scripts/devtool.sh enqueue-pr`'s own check and
   applies to trivial PRs too;
2. it is trivial, or it carries a review at content from an accepted source;
3. it is trivial, or every review thread on it is resolved;
4. it is trivial, or its diff touches no high-risk path, or one of its reviews at content is hosted.

Clause 4 is the assurance rule: a delegated review counts for an ordinary change, while a secrets,
network, trust-gate, mount, image-build, or state-locking change needs a reviewer outside the model family
that wrote it. Delegated rounds may converge intermediate fixes between hosted rounds, but clause 4 applies
to the content reported ready: when neither hosted reviewer is available, such a PR waits and is reported
as blocked rather than merging on a delegated review alone.

## Records

- **CodeRabbit** - its review object is the record, with nothing to adopt, when it carries a body or is an
  approval. Its generated summary issue comment is also a record when it carries a standalone, unquoted
  summary marker line (`summarize by coderabbit.ai`) and, inside its
  `<!-- final_review_risk_start -->` ... `<!-- final_review_risk_end -->` risk block, a standalone
  `final_review_risk_coverage` marker line outside fenced code with `kind` `reviewed` and a `coveredCommitId`
  naming the reviewed commit. A rate-limit notice (generated marker line or `Review limit reached` heading)
  never counts even when it retains an older coverage marker. A skip notice (skip marker line,
  `Review skipped` heading, or `Too many files!` heading) does not count while active; a reviewed summary
  that retains an older closed skip section still counts through the reviewed coverage marker in its risk
  block, whereas an active skip-only comment has no risk block, so an injected coverage marker outside one
  does not count. Partial coverage does not count either, and a marker quoted in prose or a code block is not
  a record. CodeRabbit
  answers a resolved thread with an empty-bodied
  `COMMENTED` review, so that shape classifies as no source and never stands in for the round covering the
  pushed content; an empty-bodied `APPROVED` review does count, because auto-approvals submits the summary as
  an issue comment and the approval with no body.
- **Greptile** - adopt it with `scripts/devtool.sh pr-review-record <n> greptile <sha> --body-file <file>`, which
  posts one `gh pr review <n> --comment` carrying
  `<!-- review-record source=greptile sha=<sha> -->` and the body quoting the confidence score, the reviewed
  commit, and the findings; the helper refuses a stale head or a pending review.
- **Delegated** - post the aggregated report with
  `scripts/devtool.sh pr-review-record <n> delegated <sha> --body-file <file>` immediately after the round, with the
  head unchanged; the helper adds `<!-- review-record source=delegated sha=<sha> -->` and refuses a stale head
  or a pending review.
- **Human** - a review by a trusted recorder other than the gate runner counts as it stands. A bot
  account (`user.type == Bot`, or a `[bot]` login) and an account without write access are not humans for
  this purpose: the trusted-recorder rule covers a human review and a marker alike.
- **Gate runner** - a `COMMENTED` review by the gate runner without a valid marker is a threaded reply,
  not a record. That account posts the loop's replies, and counting them would let the loop review its
  own work.

A marker counts only as a complete HTML comment at the start of the body, with `source` either
`greptile` or `delegated` and a `sha` (40 hex characters) equal to the review's own `commit_id`, posted by
a trusted recorder. A reply that quotes the marker is not a record, and neither is an adoption posted
after the head moved: the `sha` check is how "never adopt a stale report" is enforced in code, not just
in the procedure. The recorder check is what stops an account that can only comment from claiming a
hosted review for a high-risk change: the marker asserts that a hosted report exists, so the account
making the assertion must be one that could have obtained it.

An adoption or record is never posted for any commit but the current head. GitHub sets the review's
`commit_id` itself; the marker's `sha` is the cross-check that catches a head that moved between the
review and the recording. The helper reads `headRefOid` and refuses both a stale head, naming both commits,
and a PENDING review by the recording account: GitHub keeps one pending review per pull request, so the
record cannot be posted until it is submitted. `scripts/devtool.sh pr-review-resolve` submits it: it verifies
the thread belongs to the named PR and repository before mutating, posts the reply, resolves the thread, and
submits the PENDING review that owns the reply, so the reply becomes visible and the next record is not
blocked; it then prints the thread's path and the last commit that touched it, and `--print-fixing-commit`
reads and prints those without posting or resolving.

## Freshness

- **Fast path:** the record's commit is the head.
- **Otherwise, merge equality:** compare `git merge-tree --write-tree <base> <commit>` with `git
  merge-tree --write-tree <base> <head>`. Equal trees mean both versions of the branch merge into the same
  result, so the review still covers what the PR contributes.

The compared value is what merging the PR gives, so everything that leaves the PR's own change alone keeps
the review valid: an `update-branch` merge, a clean merge from the base, a content-preserving rebase, a
stacked upper PR retargeted after the lower merged, a base change to the same file in another hunk, and a
head that has not merged a base which has since moved. Any commit that changes the PR's own content
invalidates it, including a conflict resolution, a whitespace-only change, and the same edit moved to
another block of the file whose three lines of context are identical.

Two merges are compared rather than a patch being applied, because a patch is read through diff and apply
configuration - an external diff, a textconv driver, a whitespace mode, a `diff.noprefix` setting, or the
directory the gate runs in - each of which can hide or rewrite the change. `merge-tree` reads none of it.
A conflict on either side is a content change, so a branch that no longer merges cleanly needs a new
review; that is the fail-closed direction. The comparison also forces `merge.renormalize=false`: with
renormalization on, a clean filter rewrites both sides to the same content before merging, so different
reviewed and head changes compare equal; the queue does not renormalize, so forcing it off is the faithful
comparison. `merge-tree --write-tree` needs git 2.38 or newer.
A merge driver is the input that remains, because `merge-tree` honours it: a driver replaces git's own
three-way merge, and one that keeps a side or unions both makes two different contents produce the same
tree. The driver belongs to the checkout, not to the pull request, and git ships drivers (`union`,
`binary`) that need no configuration, so the gate does not model which driver a path can reach - it
accepts only the default. A comparison is refused when any path it reads sets the `merge` attribute, when
`merge.default` is set - even to an empty value, which names `merge..driver` - or when a driver named
`unspecified` is configured. Attribute states and driver names share their spelling (`-merge` and
`merge=unset` both read `unset`; an absent attribute and `merge=unspecified` both read `unspecified`),
which is why the gate refuses the spellings rather than resolving them. That also refuses `-merge`,
`merge=text` and `merge=binary`, which cannot hide a change on their own: a safe-list of built-ins is the
driver model this rule exists to remove. The refusal names the setting and offers the exact-head review as
the way through, which needs no comparison.

The paths are the files that differ from the base in the reviewed commit or in the head, not the pull
request's changed files: a path changed in the reviewed commit and reverted at the head still reaches the
merge while the file list omits it. They are read from the checkout root with relative output off, so a
`diff.relative` setting or the directory the gate runs in cannot hide one. An attribute or configuration
the gate cannot read refuses the comparison too. The exact-head fast path compares nothing, so a driver
never blocks it.

The base is the commit `baseRefOid` names - the base branch's tip as GitHub has it, which is what the
merge queue merges against - resolved once and used for both merges. A local branch or a remote-tracking
ref can be behind it, so neither is consulted; the commit is fetched by SHA when the checkout lacks it, and
a base that cannot be verified refuses the comparisons that need it, while the exact-head fast path does
not.

The reviewed commit is fetched by SHA when missing, and so is the head, which may have been pushed from
another checkout. Each review is compared in turn; a comparison the gate cannot run, and a permission it
cannot read, are reported only when no review counted, so an older review the checkout cannot resolve does
not hide a later review at the head. A commit or base the gate cannot resolve, or a merge it cannot run,
refuses the PR rather than assuming equality.

## Enforcement

`scripts/devtool.sh pr-review-gate <n> [<sha>]` decides clauses 2-4, prints `pass` or the failing clause with its
next action, and exits 0 or 1 (2 on usage). The optional `<sha>` names the revision the caller read: with
it, a head the gate reads that differs refuses as `review-read-failed` (exit 1), so a pass certifies that
exact revision rather than whatever the head is when the gate starts. An explicitly empty or malformed
second argument is a usage error, never the one-argument form. Triviality comes from `ci/classify-changes.sh`
under `DEVTOOL_REPO_ROOT`; a missing root fails the gate as `review-read-failed` naming it, never as an
assumption that the PR is trivial. `scripts/devtool.sh enqueue-pr` runs the one-argument gate in-process
after the review-decision preflight and, unless `--force` skips the check watch, again after it, for a
single PR and for every member of a native stack, and refuses on a non-zero exit with the gate's lines.

`scripts/devtool.sh wait-for-review <n> <sha> [timeout]` runs the gate in-process for the loop, passing `<sha>` so the
verdict cannot come from a head the waiter never read: 0 as soon as the gate reports a review at that head -
a `pass (...)`, or a `fail (unresolved-threads)` or `fail (hosted-review-required)` verdict, which are
reachable only after a review of the content was found - and likewise when the PR passes trivially
(`pass (trivial: no code change)`, printed before the gate reads any review), since it then needs none; it
prints the gate's output, whose verdict says whether the PR may be enqueued and whose `next:` line, present
only on a fail, names what remains; 3 when the head moved (the waiting review is void), 4 when CodeRabbit has
posted a rate-limit notice for this round, 5 when waiting cannot fix the gate (it exited 2, or reported
`review-read-failed` on three consecutive polls), 6 when CodeRabbit skipped the round with a `Too many files!`
notice, 1 on timeout, 2 on usage. A notice counts from the later of
the head commit's time and the newest event that asked for a round - a comment (`@coderabbitai review` or
`@coderabbitai full review`) or an addition of the `review-ready` label - compared against the comment's
latest update (`updated_at`, which equals `created_at` before an edit) so a summary edited in place to carry
the notice is seen while a notice from an earlier round on the same head is not; it must carry the notice's
own marker or heading, so a summary that quotes the wording is not one; the `Too many files!` skip is detected
from its own heading and checked before the rate-limit notice. The head's commit time is retried
when its read fails. The head is read before the gate and again, with retries, before a review is reported:
a review whose head cannot be re-read is not reported, and a push during a wait ends the wait instead of
returning a verdict for a head the caller did not ask about. The timeout is one deadline, set before the
first read: every read, the gate, and the poll sleep are bounded by the time left. A child that outlasts
it is ended with its whole process group - the gate's `gh`, `git`, and classifier children included - and
its stdout/stderr are captured to temporary files, so a descendant that left the child's group cannot hold
the caller's read on a pipe while caller redirections keep their meaning; the timeout is then reported
and the wait exits 1. A TERM or INT cancels the wait: the running child's group is sent SIGTERM, waits a
one-second grace, then gets SIGKILL and is reaped before the wait exits 143 or 130 (as a shell's `$?`
reports it), so a canceled gate cannot outlive the wait that supervised it, and a signal landing during
that cleanup does not leave the child's group with no deadline. A child that starts with nothing left gets
one second, the deadline's granularity, plus its one-second kill grace, so a child can take about two
seconds past `TIMEOUT_SECONDS`; a last poll that ends in a review runs five children (the head, the gate,
and three confirm-head reads), so the wait can run about ten seconds past it. The three-poll read-failure
count is consecutive: a poll whose gate reports a review resets it, even when that review could not be
confirmed.

`scripts/devtool.sh pr-review-state` reports the gate beside GitHub's own decision, and the two columns are not
interchangeable: `DECISION` is `reviewDecision`, which stays `NONE` on this repository because CodeRabbit is
advisory and no approval rule applies, while `GATE` is this gate's verdict. The gate is read for the PRs the
user names and not for a discovery query, which would cost a run per PR, and it is asked about the head the
row's metadata reports; when the gate refuses that head as a read failure, the row is re-read only if a
cheap head read shows the head has moved since, so a refusal with another cause (no checkout, a merge
driver, an unreadable permission) keeps its first verdict. The re-reads are bounded at three, so the
printed head and verdict name one revision. A row whose metadata reports no head is not sent to the gate;
its cell is `error`. The gate reads the unresolved-thread count through the shared GraphQL `reviewThreads`
query rather than invoking state; state evaluates the gate in-process (`EvaluateGate`) for its GATE column,
so `--no-gate` only skips that column on named PRs. Snapshot discovery (`--mine`/`--search`) sorts and
deduplicates, refuses rather than truncates at the 1000-PR limit, and state pagination caps, missing
cursors, or an incomplete page fail closed; the snapshot JSON schema and table remain the documented
shape and the snapshot is written under a temporary directory whose path the table prints. The snapshot
also carries `review_body`: the latest non-empty CodeRabbit review
body or reviewed summary issue comment, preferring an at-head review object over an at-head summary comment
(the review object carries the detailed body), then an older review object, then an older summary comment.
Review objects parse their prompt block, falling back to rendered failed pre-merge check table rows when
the prompt lists no failed check; a summary issue comment has none, so its `**Architecture findings**` and
`**Retained concerns**` bullets and rendered failed pre-merge check table rows supply `findings` and
`failed_pre_merge_checks`, and `at_head` tells whether that review's covered commit is the snapshot head;
the table's `BODY` column
summarizes the findings and checks. A push leaves the previous body in
place until the next CodeRabbit review, so findings from an older head remain in `review_body` and flagged by
`--attention` but are stale rather than current-head feedback. The
state command's `--attention` filter treats `NONE` as no signal - it flags a decision that is neither
`APPROVED` nor `NONE`, a check that is not pass or skipping, a DIRTY/BLOCKED/CONFLICTING merge state, an
unresolved thread, a review body with a finding or failed pre-merge check, a merge-queue entry that is
`UNMERGEABLE`, or a GATE verdict of `fail` or `error` (a gate that printed no verdict has not said the PR
may be enqueued). A discovered row has no gate and is not flagged for it.

## Command contracts

The PR-review workflow commands are flat `cmd/devtool` subcommands with thin wrappers; sibling commands
call each other in-process and never shell out to a ported command. `pr-review-state`, `pr-review-record`,
`pr-review-resolve`, `pr-review-gate`, and `wait-for-review` are contracted above; the remaining commands
keep these contracts:

- **`wait-for-checks <PR> <HEAD_SHA> [--required] [--timeout S] [--interval S]`**: polls `gh pr checks`
  (`--required` reads only required checks), takes the latest check per name with an empty `startedAt`
  treated as newer than a dated one, and binds the verdict to `HEAD_SHA` - the head is read before every
  checks read and re-read with retries before a pass or failure, refusing a mismatch or a move. A required
  fail/cancel fails; pending checks retry at `--interval`; failed or unreadable reads retry with
  exponential backoff (`--interval` start, cap `WAIT_FOR_CHECKS_MAX_BACKOFF` default 120s) until
  `--timeout` (default 3600s). The default scope also waits for advisory checks to settle and names
  advisory failures on the success line; `--required` skips them. Exit 0 pass at the bound head, 1
  failure/head mismatch/timeout, 2 usage.
- **`wait-for-greptile <PR> <SHA> [TIMEOUT_SECONDS] [--body-file FILE] [--record] [--poll S]`**: polls issue comments for
  Greptile's bot summary whose footer names the full SHA, prints the adoption body (confidence score,
  reviewed commit, findings, marker removed), optionally writes it, and with `--record` calls
  `pr-review-record` in-process as a greptile record. Poll interval defaults to 20s
  (`WAIT_FOR_GREPTILE_POLL_SECONDS`); one deadline (default 900s) is checked between reads, and a failed
  read retries. Exit 0 found/recorded, 1 timeout/failure, 2 usage.
- **`coderabbit-allowance`**: counts this account's triggers (unfenced/unindented `@coderabbitai review` or
  `@coderabbitai full review` comments and `review-ready` label adds) in the rolling hour, newest-first
  paginated, and prints `free` or `spent until <time> (<trigger url>)` naming the older of the two most
  recent triggers; exit 0 free, 3 spent, 1 read failure, 2 usage.
- **`request-coderabbit <PR> [--comment]`**: refuses more than 100 changed files (exit 4) and a spent
  allowance (exit 3) before adding `review-ready` (default) or commenting `@coderabbitai review` (when the
  label is already present or `--comment` is set); exit 0 requested, 1 failure.
- **`request-coderabbit-review [--once] [--dry-run] [--list]`**: selects at most one eligible open PR per
  pass (filters and ordering in the review guide), locating `ci/classify-changes.sh` under
  `DEVTOOL_REPO_ROOT`; `--list` prints selection order without allowance checks or writes, `--dry-run`
  previews without writing or waiting, `--once` returns when both slots are spent instead of idling until
  reset, and the head is re-read before writing. `REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS` (default 900)
  tunes the settle window.
- **`enqueue-pr [--force] <PR> | --stack <bottom>...<top> | --native-stack <PR>`**: runs conflict,
  `CHANGES_REQUESTED`, and in-process review-gate preflights, watches required checks unless `--force`,
  submits the REST async merge pinned to the read head, copies the linked issue's `needs-backport` label
  onto the PR, and in the stack modes polls admission/drop. A single-PR run returns when `enqueuePR`
  completes, so it confirms the enqueue request but not queue admission or a later drop; only the stack
  paths call `waitMergedAll`. A manual stack retargets each upper PR to the default branch after the
  lower merges and waits for each to merge; a native stack watches pending members bottom-up, pins and
  re-reads each head and review decision, requests landing through the top pending member, and waits for
  pending members. Tuning knobs: `ENQUEUE_PR_RETRY_SECONDS`, `ENQUEUE_PR_POLL_SECONDS`,
  `ENQUEUE_PR_ADMIT_POLLS`, `ENQUEUE_PR_SETTLE_SECONDS`, `ENQUEUE_PR_API_VERSION`; the in-process gate
  needs `DEVTOOL_REPO_ROOT`. Exit 0 landed/enqueued, 1 refusal/failure/timeout, 2 usage.
- **Shared process contract**: child `gh`/`git`/classifier processes run through `internal/devtool/proc`
  in their own process groups, with bounded deadlines and temp-file stdout/stderr capture. Teardown
  follows context cancellation or a deadline expiry the caller supplied: expiry makes the command report
  its timeout result and exit 1, and `SIGTERM`/`SIGINT` cancellation exits 143/130 after TERM, a
  one-second grace, and KILL to the group. Not every command sets a deadline (`proc.Run` creates none;
  for example `wait-for-greptile` checks its own timeout between reads, so one blocked read may outlast
  it). The retired script-path override environment variables are not supported.

A verdict describes one revision. The head is read before the changed files and re-read before a pass, so
the files, reviews, and threads behind a verdict cannot come from two pushes; a head that moved refuses the
run and asks for a re-run. A caller that names its own revision gets a verdict about that revision or a
refusal, never a pass about another push. The changed-file list has to match the pull request's own count:
GitHub's file endpoint returns at most 3,000 files, and a short list would make the trivial and high-risk
clauses unsound, so a short one refuses the run too.

This is a preflight, not a queue guarantee: it stops submission on the state it reads, and a state change
after the read is not covered. A required status check is the documented next step if the rule must also
hold for merges made through the web UI; it is not implemented. Dependabot PRs are outside the gate: the
`maintain` skill merges them under its own rules.

## Review churn

**Churn** is a review episode whose successive rounds produce findings on the same file, whose findings
recur on the same mechanism, and whose fixes have added cases rather than removed them. The loop's only
move - address the finding - is additive by construction, so on a churning PR it manufactures a brittle,
oversized solution that a human later replaces.

Volume alone is not churn: a large PR whose findings spread over many files is converging.

### Detection

Two `gh` reads per PR, no local state. Candidate paths are the pull request's changed files together with
the paths its inline comments name; per path, add the root inline review comments' distinct
`pull_request_review_id` values to the delegated records whose body names the path, then take the top path.
Root comments only (`in_reply_to_id` null), because a reply is written by the loop's own account and GitHub
files it under a new review, so counting replies inflates a handful of rounds into dozens. A delegated
record carries its findings in one aggregated body and leaves no inline comments, so the comment read
cannot see it; the candidate set has to come from both sources, and be summed before the top path is
chosen, or a path with delegated rounds alone never appears. The signal fires when the top path has at
least six review rounds, or when a finding supersedes a fix already made for an earlier finding on the
same path.

### The check

One bounded deliberation per episode, run by the coordinator or a `reviewer` subagent with the PR number
and the churn path. It reads the path's threads across all rounds and its commits, and answers:

1. **One class or many?** The same failure surface (a parser, a probe, a rule), or distinct behaviors on
   one file? Distinct means `continue`.
2. **What did the fixes do?** Move the design - narrow a contract, delete a branch - or only add cases?
3. **Is there an obvious simplification?** At least one candidate must meet the bar.
4. **Which findings are real but out of scope?** Those are deferred, not fixed and not parked.

### The bar for "obvious"

A simplification qualifies only if it, without widening the PR's stated scope:

- deletes the mechanism the findings keep patching, because nothing else needs it; or
- closes the input domain: accept a strict subset and reject the rest with an actionable message; or
- delegates or enumerates exhaustively: use the real parser, or a scan that cannot miss a case.

Disqualified: another guard, flag, config key, or special case; a test that emulates a foreign tool; a
candidate that fixes today's findings but leaves the failure surface open. The self-test: it removes lines
or removes a shape of input; if neither, it is not a simplification.

### Verdicts

Exactly one per check: `continue`, `simplify`, `defer`, or `park`. `defer` may accompany `simplify` or
`park`, but it cannot be the only verdict when a simplification also qualifies.

- **`continue`** - the findings are independent or the fixes moved the design. Resume the loop; no
  comment, no marker.
- **`simplify`** - implement exactly one qualifying candidate in one commit, with the tests that pin the
  narrowed shape. Reply on every superseded thread with the commit and what replaced it, and resolve it.
  Update the base it already targets, then request one review on the settled head; retarget only after a
  lower PR in a stack merges, since retargeting early puts the lower PR's diff in this one. Post
  `<!-- review-churn:check head=<sha> verdict=simplify path=<path> -->` as an issue comment on the PR.
  One simplification per path per episode: after a marker names a path, a second `simplify` there is
  `park`, while `continue` and `defer` stay available for a finding that is not the mechanism the marker
  names.
- **`defer`** - for each finding that is real and definitely out of scope, file one follow-up issue, reply
  with its link, and resolve the thread. Definitely out of scope means all of: the finding describes
  behavior this PR does not change or a capability it explicitly excludes; it is not required by a
  required check, a governing spec, or the PR's stated goal (those are fixed); and it is concrete enough
  for someone else to action or decide. One issue per root cause, at most three per episode; more means
  the PR's scope was wrong, which is `park`. The coordinator files it. Deferral does not reset the
  episode.
- **`park`** - no candidate meets the bar, or a second `simplify` verdict lands on the same path. Post one
  comment with the evidence (rounds and threads per path, the one class, the rejected candidates and why,
  the deferred findings) and the marker `<!-- review-churn:check head=<sha> verdict=park path=<path>
  -->`, add the `review-churn` label, and drop the PR from the batch: no fix rounds, no pushes, no review
  requests, no check-fixing. If the label cannot be added, say so in the batch report: the marker still
  records the park in the PR's comments, but a later selection reads the label. It stays open, branch intact. Parking is not a question to
  the user; it is the loop declining to spend more rounds on an undecided approach.

### State

GitHub is the only state store.

- **Parked:** the `review-churn` label, or a marker whose verdict is `park` when the label could not be
  added. PR selection skips the label; a park marker without the label is reported so a maintainer adds
  it. Handling a parked PR requires the user to name it. A maintainer creates the label once; the loop
  never creates labels.
- **Episode:** the marker above, read by grepping the PR's issue comments for `review-churn:check`.
  `continue` and `defer` write no marker.

### Interaction

- **Contradiction.** A fresh finding that contradicts an implemented one is churn when the disagreement is
  about *how to satisfy both*; when it is about *which behavior is wanted*, it is the user's decision and
  the loop raises it.
- **Review rounds.** A simplification invalidates the standing review; request the round after it, on a
  settled head.
- **Stacks.** Parking an upper PR leaves the lower one alone. A simplification on a lower PR moves its
  head, so the upper PR's checks are stale after retarget and must be re-run.
- **Checks and mutation.** Parking stops check-fixing too. A churn check never runs mutation: a
  simplification removes code, so CI's own run is the validation.
- **Explicit user instruction.** A user who names a parked PR is asking to handle it; the label is a
  default for batch selection, not a veto.

## Non-goals

- No approval requirement and no ruleset change; reviews stay advisory in substance.
- No required status check; enforcement is the enqueue preflight.
- No review scheduler, daemon, or per-source budget ledger.
- No local churn journal, detector script, or per-PR worktree state.
- No automatic close, branch deletion, or rewrite beyond the one simplification.
- No corroboration of a `greptile` record against Greptile's own summary comment: the marker is the
  recorder's assertion, and the recorder is trusted by account, not by a shared secret.
