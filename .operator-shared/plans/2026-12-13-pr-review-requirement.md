# Review requirement for pull-request landings

**Status:** design spec, accepted approach A of the brainstorm. Not yet implemented.

**Goal:** a non-trivial pull request enters the merge queue only after a review of its current
content, by one of three sources; a trivial one may enter unreviewed. Reviews stay advisory in
substance — they comment, they do not approve — but become required in fact.

## Current state

- The `protect main` ruleset sets `required_approving_review_count: 0`, requires no review status
  check, and leaves `required_review_thread_resolution` off, so GitHub itself lets an unreviewed PR
  merge.
- `scripts/enqueue-pr.sh` refuses only a standing `CHANGES_REQUESTED` review decision.
- 39 of the last 40 merged PRs carried at least one review; the one without a review was docs-only
  (#1144). The gap is small, so this is a guardrail, not a rework.
- #1184 (open) makes CodeRabbit opt-in (`review-ready` label) and advisory
  (`auto_approvals.enabled: false`): it posts no approval and no change request, which is what
  previously blocked the queue. Its review still pins `commit_id` — #1160 merged with its only
  review on `1de3e536` and a substantive commit after it at `8700d011`.
- Greptile posts one issue comment (`<!-- greptile_summary -->`, confidence score, reviewed-commit
  footer) and never a review object; it can be started with `@greptileai`, it bills per run, and it
  commented on 3 of the last 40 PRs.
- The loop already dispatches a fresh `reviewer` subagent every round; that review reaches no one
  but the caller.

## Terms

- **Trivial:** `ci/classify-changes.sh` prints `code=false` for the PR's changed-file list. That
  keeps one definition of "not code", already mirrored in four places and kept in sync by
  `ci/check-ci-guards.sh`. No fifth copy.
- **Accepted source:** CodeRabbit, Greptile, a delegated review, or a human review by a non-bot
  account (§Records).
- **Review at content:** the record's commit and the current head have the same pull-request diff
  (§Freshness).
- **Hosted source:** CodeRabbit, Greptile, or a human reviewer. A delegated review is not hosted.
- **High-risk paths:** `internal/sandbox/envsecret/`, `internal/sandbox/secretbinding/`,
  `internal/sandbox/network/`, `internal/projectguard/`, `internal/projecttrust/`,
  `internal/sandbox/mounts/`, `internal/sandbox/image/`, `internal/upgrade/`,
  `internal/atomicwrite/`, `internal/sandbox/state/`. They are the path form of the high-risk
  bullets in `.coderabbit.yaml`'s `merge_risk_instructions`; that file is the prose source, the
  gate is the path form.

## The gate

A pull request may be enqueued when all of these hold:

1. no standing `CHANGES_REQUESTED` review decision (unchanged, applies to trivial PRs too);
2. trivial, or it carries a review at content from an accepted source;
3. trivial, or every review thread on it is resolved;
4. trivial, or its diff touches no high-risk path, or one of its reviews at content is from a
   hosted source.

4 is the accepted answer to the assurance question: a delegated review counts for an ordinary
change, while a secrets, network, trust-gate, mount, image-build, or state-locking change needs a
reviewer outside the model family that wrote it. When neither hosted reviewer is available, such a
PR waits and is reported as blocked rather than merging on a delegated review alone.

## Records

- **CodeRabbit** — its review object is the record. Nothing to adopt.
- **Greptile** — adopt it by posting one `gh pr review --comment` that quotes the confidence score,
  the reviewed commit from its footer, and the findings, with the marker
  `<!-- review-record source=greptile sha=<sha> -->`. Adopt only when Greptile's reviewed commit is
  the current head; a moved head means asking `@greptileai` again, never adopting a stale report.
- **Delegated** — post the reviewer subagent's report as `gh pr review --comment` with
  `<!-- review-record source=delegated sha=<sha> -->`, immediately after the round, with the head
  unchanged.
- **Human** — a review by a non-bot account other than the repository owner counts as it stands, and
  satisfies the hosted requirement: a person read the change. A bot account other than CodeRabbit and
  Greptile (`user.type == Bot`, or a `[bot]` login) is not a human review. A review by the owner account
  without a `review-record` marker does not count; that account posts the loop's threaded replies, and
  counting them would let the loop review its own work.

A marker counts only as a complete HTML comment at the start of the body, with `source` either
`greptile` or `delegated` and a `sha` equal to the review's own `commit_id`. A reply that quotes the
marker is not a record, and neither is an adoption posted after the head moved: that `sha` check is how
the "never adopt a stale report" rule is enforced in code, not just in the procedure.

An adoption or record is never posted for any commit but the current head. GitHub sets the review's
`commit_id` itself; the marker's `sha` is the cross-check that catches a head that moved between the
review and the recording.

## Freshness

- **Fast path:** the record's commit is the head.
- **Otherwise, content equality:** hash `git diff --binary "$(git merge-base <base> <commit>)" <commit>`
  for the record's commit and for the head; equal hashes mean the review still covers the content.

Accepted transitions — an `update-branch` merge, a clean merge from the base, a content-preserving
rebase, and a stacked upper PR retargeted after the lower merged — leave the diff equal and keep the
review valid. Rejected: any commit that changes the PR's own content after the review, including a
conflict resolution during an update.

The reviewed commit must be in the local object database; fetch it by SHA when missing. A commit
that cannot be fetched refuses the gate rather than assuming equality.

## Choosing a source

- **Rounds** use the delegated reviewer. It is unbounded, sees the specs, and consumes no hosted
  allowance. Its record is the per-round feedback.
- **Before enqueue**, if no counting review exists, request one: CodeRabbit through the
  `review-ready` label (one round; a later push does not re-review) or `@coderabbitai review`. If its
  reply is a rate-limit notice, request Greptile with `@greptileai` instead of waiting out the
  window; its summary is adopted when it lands.
- **Greptile** is requested at most once per PR per batch, and not at all when a Greptile summary at
  the head already exists.
- **One trigger path.** The skill requests reviews and posts records; subagents neither request nor
  record. No request is issued while a review is running, and the head is settled first — the
  existing round rule.

## Enforcement

- `scripts/pr-review-gate.sh <n>` prints `pass` or the failing clause with its next action, and exits
  0 or 1. Read-only, standalone, testable on its own.
- `scripts/enqueue-pr.sh` calls it after the `CHANGES_REQUESTED` preflight and refuses on a non-zero
  exit, naming what is missing.
- The skill checks it before requesting enqueue and reports per PR which source reviewed which
  commit, or that the trivial exemption applied.
- This is a preflight, not a queue guarantee, exactly like the existing review-decision check. A
  required status check is the documented next step if the rule must also hold for merges made
  through the web UI; it is not part of this change.

## Interaction

- **#1184:** once CodeRabbit is advisory, this gate is what makes a review matter. If #1184 is
  reverted, the gate still works — it reads presence, not approval.
- **Review churn:** a parked PR is never enqueued, so the gate does not apply to it. A
  simplification commit invalidates the standing review; request the round after it, not before.
- **Stacks:** the gate is evaluated on the upper PR after its retarget; content equality keeps the
  existing review valid when only the base moved.
- **Dependabot:** out of scope. `maintain` merges those under its own rules and does not call this
  gate.
- **Mutation, leftovers, coverage:** separate signals, unchanged.

## Non-goals

- No approval requirement and no ruleset change; no restoring `auto_approvals`.
- No required status check in this change.
- No review scheduler, daemon, or per-source budget ledger beyond what the reviewers' own comments
  report.
- No change to the required-check set, the merge queue, or the churn protocol.

## Implementation surface

- `scripts/pr-review-gate.sh` (new) and `test/scripts/pr_review_gate_test.go`, with git fixtures for
  the freshness cases.
- `scripts/enqueue-pr.sh` (one call) and `test/scripts/enqueue_pr_test.go`.
- `.agents/skills/handle-pr-feedback/SKILL.md` — request, adopt, record, and refuse-to-enqueue.
- `.operator-shared/guides/ai-code-review.md` — the records, markers, and the source order.
- `.operator-shared/guides/github-workflow.md` — the enqueue preflight's new clause.
- A `changelog.d/<pr>.chore.md` fragment: `scripts/` is production code.

## Acceptance criteria

1. A docs-only PR with no review enqueues.
2. A Go change with no review refuses, naming the request step.
3. A Go change carrying a delegated record at its head enqueues.
4. A change touching a high-risk path with only a delegated record refuses, naming the hosted
   requirement.
5. A review at an older commit with a later fix refuses; the same review with only an `update-branch`
   merge between it and the head enqueues.
6. A PR with an unresolved review thread refuses.
7. A head that moves between a Greptile review and its adoption is not adopted; the gate refuses
   until a review at the new head exists.
