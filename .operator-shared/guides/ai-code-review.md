---
description: 'How this repo''s AI PR reviewers are set up - the hosted Greptile reviewer on PRs and CodeRabbit (repo config), the maintainer-run correctness-review skill, the plan constraints on CodeRabbit''s risk settings, and the reviewer-round and enqueue-preflight mechanics that follow from them.'
read_if: 'Working on this repo''s AI code-review setup or CodeRabbit configuration (merge/security risk instructions, path instructions, auto-approvals, tools, the label-gated auto-review opt-in); adding or replacing a reviewer bot; running a reviewer round and landing the result; or diagnosing CodeRabbit behaviour such as a withheld approval or `scripts/enqueue-pr.sh` refusing a PR on its review decision; or using `scripts/pr-review-state.sh`''s discovery and attention rows to pick the next PR.'
---

# AI code review

Two hosted AI reviewers run on this repo, treated as peers - neither is the other's fallback:

- **Greptile** - the hosted reviewer that comments on pull requests as `greptile-apps[bot]`. Conditional on the repo clearing Greptile's OSS bar (50+ stars, OSI license); see `research/greptile-oss-program-alternatives.md`.
- **CodeRabbit** - configured in-repo by `.coderabbit.yaml` plus Markdown instruction documents in `.coderabbit/instructions/`. Free on public repos (Team-tier features, no application).

### CodeRabbit OSS plan limits

- **PR reviews:** 1-10 per developer per hour, scoped per repository; the tier varies with the repository's star count. Rolling window, not a reset quota. Repositories under 10 stars can require a manual trigger (`@coderabbitai review`).
- **Files per PR review:** 100-300, varying with project community and popularity; reviews over 500 selected files are skipped.
- **IDE reviews:** 1 per developer per hour. **CLI reviews:** 3 per developer per hour.
- **PR chat:** 25 messages per developer per hour, in a fixed one-hour window per repository-owning account.
- **Security:** the OSS page advertises "Security reviews on pull requests by default", but a Security Architecture Review (which `max_security_risk` needs) is documented as Advanced-and-above only, so the limit still withholds every approval. Custom recipes and Pre-Merge Checks are available only under the public-repository exception (up to 10 each).
- The published adaptive Fair Usage bands cover seat-based plans (Essentials/Team/Advanced/Enterprise), not OSS. No star-to-limit mapping is published; the evidence and the observed caps are in `research/coderabbit-oss-plan-limits.md`.

Separately, `.agents/skills/correctness-review/` is a maintainer-run local correctness review. It dispatches a
`reviewer-large` subagent and writes a report for the maintainer; it does not post to GitHub and does not run Greptile.

## CodeRabbit configuration

`.coderabbit.yaml` (V2 schema) holds the two risk-instruction blocks, `auto_approvals`, the label-gated auto-review
switch and tone/profile, and the knowledge-base guidelines. Path-scoped guidance is one Markdown document per area in
`.coderabbit/instructions/` (each with `id`, `name`, `paths` front matter); the directory works with the V2 schema, so
there is no `reviews.path_instructions`.

### Constraints that shaped the settings

- **`max_security_risk` is unset and cannot be set on the OSS plan.** Security Architecture Review requires CodeRabbit Security (Advanced/Enterprise). Without it the assessment is unavailable on every pull request, so the limit would withhold every approval once approvals are enabled. `security_risk_instructions` is likewise inert until Advanced.
- **The changelog fragment is not a CodeRabbit instruction or check** - the required `changelog` CI check already enforces presence and slug.
- **`auto_approvals` is off, so CodeRabbit posts no review decision.** It comments on findings but never requests
  changes or approves, and with the decision off `@coderabbitai approve` only resolves threads. Turning it off stops
  new change requests; one already posted keeps blocking until it is dismissed (below). Branch protection requires no
  approvals and lists no CodeRabbit check, so its approval bought nothing while a change request cost a round; a formal
  gate would need the ruleset to require an approving review (or the `CodeRabbit` check) as well. If one is wanted,
  `enabled: true` with `max_merge_risk: low` approves low-risk reviews and holds Moderate and above, and
  `min_blocking_severity: major` leaves only Major/Critical findings blocking (an actionable finding without a severity
  still blocks).
- **Trust:** with the configuration file in the repo, a trusted same-repo pull request is reviewed with its own branch's configuration. To pin every review to the default branch, set the web UI's Configuration source to Default branch and turn off Allow configuration changes from trusted PRs.

## Review rounds

Automatic review is off: `reviews.auto_review` sets `enabled: false` with `labels: ["review-ready"]`, so adding that
label to a pull request starts one review, and `auto_incremental_review: false` keeps a later push from spending
another. Comment `@coderabbitai review` to start a round by hand, including the re-review after a push. The label path
still honours `base_branches` and `ignore_usernames`: a `release/*` backport pull request from `github-actions[bot]` is
excluded by `ignore_usernames`, so labelling it does nothing and it needs an explicit request. The allowance these
switches bound is documented under [CodeRabbit OSS plan limits](#coderabbit-oss-plan-limits).

A review request is bound to the head it was issued on. Pushing, retargeting the base, or updating the
branch between the comment and the run makes CodeRabbit answer *"Pull request base or head changed"* and
post no review at all. Retarget and update first, then ask once; don't push while a review is running.

CodeRabbit reviews incrementally, and a round now lands as `COMMENTED` comments: no approval, no change request.
Reply on each addressed thread with the commit or test that closes it and resolve it, so the next round starts clean;
an unaddressed finding never blocks the queue. A `CHANGES_REQUESTED` can now only come from a human reviewer or
another bot, and is cleared by an explicit approving review or a dismissal from someone authorized to dismiss it.
`scripts/enqueue-pr.sh` refuses an observed `CHANGES_REQUESTED`; its preflight and limits are in
`.operator-shared/guides/github-workflow.md`.

Disabling the decision does not remove decisions already posted. On an open pull request still showing a
`CHANGES_REQUESTED` from `coderabbitai[bot]`, find the review id and dismiss it once with write access:

```console
gh api repos/inoio/agents-sandbox/pulls/<pr>/reviews \
  --jq '.[] | select(.user.login == "coderabbitai[bot]" and .state == "CHANGES_REQUESTED") | .id'
gh api --method POST repos/inoio/agents-sandbox/pulls/<pr>/reviews/<review-id>/dismissals \
  -f message='Superseded: CodeRabbit is advisory'
```

`scripts/pr-review-state.sh` snapshots the same state to a file for a briefing. Its `checks` array is
the full `statusCheckRollup` set with a derived bucket, and `--attention` flags a check that is neither
`pass` nor `skipping`. It does not classify checks as required or advisory; `scripts/enqueue-pr.sh`'s
`gh pr checks --required` read is the authoritative merge preflight. `--mine --attention` selects the
open PRs that need action, and `--search` takes any `gh pr list --search` query; a discovery that reaches
the list limit is refused rather than truncated.

CodeRabbit pauses itself in two ways. A commit-limit pause posts "Reviews paused"; comment
`@coderabbitai resume` to continue. A re-request on an already-reviewed head answers "Already reviewed the
last commit. Use `@coderabbitai full review`", so comment `@coderabbitai full review` to force a full pass
(the incremental re-request will not run). The OSS plan also includes a small number of reviews per hour
(see the plan limits above), and a burst of pushes spends it; a review that never arrives because the
allowance is spent is not a head mismatch. A standing `CHANGES_REQUESTED` still clears only by an approving
review or a dismissal, whichever of these recovers the review.

## Not covered here

Whether a pull request needs a human reviewer, the merge queue, and the required-check set are `specs/ci/ci-pipeline.md`; this guide covers the reviewers and how to run their rounds.
