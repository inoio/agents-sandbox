---
name: handle-pr-feedback
description: Work a set of PRs to mergeable — CI checks, reviewer rounds (CodeRabbit/Greptile), mutation and leftover comments, stacked PRs, merge-queue enqueueing — improving mergeability without decisions and raising the decisions that are needed.
---

# Handle PR feedback

The goal is to handle CI checks and quality feedback on PRs and getting them mergeable.

## Procedure

Make sure a set of PRs has been identified. For all of them, check their merge status, especially:

* ci red/green
* mutation survivors comment (result of mutation CI job)
* leftovers comment (left by implementer)
* greptile comments
* up-to-dateness towards origin/main

Wait for the checks to settle with `gh pr checks <PR> --watch` (it blocks until every check reports and prints the final table). Don't poll `gh pr checks` behind `sleep`s: it burns turns and can read a still-pending state.

Per PR, task a subagent with fixing these issues. If any decision is needed or appropriate, it shall raise that decision, which you then raise to the user for decision. Mutation runs are expensive, therefore mutations shall be handled by reports without running mutation tests. Kill validation is left to CI. Per PR/subagent, review-fix-loop until done (retasking implementer, fresh reviewer subagent every review round), then push — pushing the fixes is part of the requested work, landing is not.

Request a reviewer round on a settled head: retarget the base and update the branch first; pushing or retargeting while a review runs discards that run. A stacked upper PR is the exception: keep its base on the lower PR until that PR merges, because retargeting early puts the lower PR's changelog fragment in its diff and the required `changelog` check rejects the slug. After the lower merges, retarget and update the upper PR so its check reruns against the narrower diff (mechanics: `.operator-shared/guides/github-pr-workflow.md`). A reviewer that has already commented incrementally may answer a re-request with `COMMENTED` and no new decision; the older decision stands until the reviewer approves again or the request is dismissed, so reply on each thread with the fixing commit or test, resolve it, and re-request so the reviewer can approve.

When a fresh finding contradicts one you already implemented, stop and raise the decision instead of implementing the newer one: the two pending findings mean the reviewer and the earlier fix disagree about a contract the user owns.

When the user explicitly authorizes landing the selected PRs, land with `scripts/enqueue-pr.sh <PR>` (or
`--stack <bottom> … <top>`); it waits for the required checks, and its preflight refuses a conflict and an
observed `CHANGES_REQUESTED` review decision (`.operator-shared/guides/github-pr-workflow.md`). Required
checks are scoped to the head commit, so retargeting a stacked upper PR keeps the results observed for
that head; the merge queue re-runs them on the rebuilt merge commit and ejects only if that run fails, as
for any PR.
