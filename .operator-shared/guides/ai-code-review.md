---
description: How this repo's AI PR reviewers are set up - the hosted Greptile reviewer on PRs and CodeRabbit (repo config), the maintainer-run correctness-review skill, the plan constraints on CodeRabbit's risk settings, and the reviewer-round and enqueue-preflight mechanics that follow from them.
read_if: Working on this repo's AI code-review setup or CodeRabbit configuration (merge/security risk instructions, path instructions, auto-approvals, tools); adding or replacing a reviewer bot; running a reviewer round and landing the result; or diagnosing CodeRabbit behaviour such as a withheld approval or `scripts/enqueue-pr.sh` refusing a PR on its review decision.
---

# AI code review

Two hosted AI reviewers run on this repo, treated as peers - neither is the other's fallback:

- **Greptile** - the hosted reviewer that comments on pull requests as `greptile-apps[bot]`. Conditional on the repo clearing Greptile's OSS bar (50+ stars, OSI license); see `research/greptile-oss-program-alternatives.md`.
- **CodeRabbit** - configured in-repo by `.coderabbit.yaml` plus Markdown instruction documents in `.coderabbit/instructions/`. Free on public repos (Team-tier features, no application).

Separately, `.agents/skills/correctness-review/` is a maintainer-run local correctness review. It dispatches a
`reviewer-large` subagent and writes a report for the maintainer; it does not post to GitHub and does not run Greptile.

## CodeRabbit configuration

`.coderabbit.yaml` (V2 schema) holds the two risk-instruction blocks, `auto_approvals`, auto-review and tone/profile, and the knowledge-base guidelines. Path-scoped guidance is one Markdown document per area in `.coderabbit/instructions/` (each with `id`, `name`, `paths` front matter); the directory works with the V2 schema, so there is no `reviews.path_instructions`.

### Constraints that shaped the settings

- **`max_security_risk` is unset and cannot be set on the OSS plan.** Security Architecture Review requires CodeRabbit Security (Advanced/Enterprise). Without it the assessment is unavailable on every pull request, so a security risk limit withholds every approval. `security_risk_instructions` is likewise inert until Advanced.
- **The changelog fragment is not a CodeRabbit instruction or check** - the required `changelog` CI check already enforces presence and slug.
- **`auto_approvals.max_merge_risk: low`** makes CodeRabbit approve routine pull requests and hold Moderate and above for a human. This is independent of the merge queue.
- **Trust:** with the configuration file in the repo, a trusted same-repo pull request is reviewed with its own branch's configuration. To pin every review to the default branch, set the web UI's Configuration source to Default branch and turn off Allow configuration changes from trusted PRs.

## Review rounds

`auto_review.base_branches` covers `^main$` and `^release/.*$` only, so a PR stacked on another PR gets no
automatic review: comment `@coderabbitai review` after each push to it.

A review request is bound to the head it was issued on. Pushing, retargeting the base, or updating the
branch between the comment and the run makes CodeRabbit answer *"Pull request base or head changed"* and
post no review at all. Retarget and update first, then ask once; don't push while a review is running.

CodeRabbit reviews incrementally. A re-review can come back `COMMENTED` with no decision, which is not an
approval: a standing `CHANGES_REQUESTED` is cleared only by an explicit approving review or by a dismissal
from someone authorized to dismiss it, not by a newer `COMMENTED` review. Reply on each addressed thread
with the commit or test that closes it, resolve the threads, and request the review again;
`mergeStateStatus: CLEAN` with no `CHANGES_REQUESTED` is enqueueable. `scripts/enqueue-pr.sh` reads GitHub's
aggregate `reviewDecision` and refuses on an observed `CHANGES_REQUESTED` — a preflight, not a guarantee
the queue will not eject the PR.

## Not covered here

Whether a pull request needs a human reviewer, the merge queue, and the required-check set are `specs/ci/ci-pipeline.md`; this guide covers the reviewers and how to run their rounds.
