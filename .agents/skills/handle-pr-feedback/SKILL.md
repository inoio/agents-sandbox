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

Before briefing a fix for a red check, confirm the failure is not already fixed on the base or the PR head. Compare the failing file or path with `origin/main` and the PR head (`git log -S '<symbol>' origin/main -- <path>`, `git show origin/main:<path>`; fetch the PR head first, then `git show <pr-head-sha>:<path>`), and put the result in the subagent brief: either "the fix is absent" with the evidence, or "already fixed upstream, re-run/update the branch instead". For an upper member of a stack, read its own base with `gh pr view <n> --json baseRefName`, fetch that branch, and inspect its tip too: a fix that only the lower PR carries is in neither `origin/main` nor the upper PR's head. A red that reproduces only because the branch predates a merged fix otherwise invites a duplicate PR that has to be closed.

Enumerate every unresolved review thread before dispatching: run `scripts/pr-review-state.sh <PR>...` and read the file-backed snapshot it prints rather than a truncated terminal table. The script pages through `reviewThreads` to completion, so every thread page is in the snapshot. List every thread id from the snapshot's `unresolved_threads` in the subagent brief, require a disposition for each id (fixed with its commit/test, or an explicit reason to leave it), and after each push re-run the snapshot and confirm the unresolved count is zero before requesting re-review. Never dispatch from a partial thread list.

Per PR, task a subagent with fixing these issues. Shape the task before dispatch: dispatch every per-PR fix and every review round to `implementer-large`; its scope covers race or concurrency reasoning, a cross-file redesign, and "invent a deterministic test seam", where a small implementer stalls. If a subagent has no green commit after roughly 30 minutes, or its own reproducer still fails after two attempts, stop it and re-scope (narrow the task, split it, or dispatch the narrowed part again); do not let it keep spinning. If any decision is needed or appropriate, it shall raise that decision, which you then raise to the user for decision. Mutation runs are expensive, therefore mutations shall be handled by reports without running mutation tests. Kill validation is left to CI. Per PR/subagent, review-fix-loop until done (retasking implementer, fresh reviewer subagent every review round), then push — pushing the fixes is part of the requested work, landing is not.

Request a reviewer round on a settled head: retarget the base and update the branch first; pushing or retargeting while a review runs discards that run. A stacked upper PR is the exception: keep its base on the lower PR until that PR merges, because retargeting early puts the lower PR's changelog fragment in its diff and the required `changelog` check rejects the slug. After the lower merges, retarget and update the upper PR so its check reruns against the narrower diff (mechanics: `.operator-shared/guides/github-workflow.md`). Start the round by adding the `review-ready` label or commenting `@coderabbitai review`; CodeRabbit starts no review on a push. It is advisory — no approval, no change request — so reply on each addressed thread with the fixing commit or test and resolve it, and dismiss a standing `CHANGES_REQUESTED` from it rather than re-requesting (`.operator-shared/guides/ai-code-review.md`). Greptile and human reviewers still answer a re-request with a decision, so request theirs again after the fixes.

When a fresh finding contradicts one you already implemented, stop and raise the decision instead of implementing the newer one: the two pending findings mean the reviewer and the earlier fix disagree about a contract the user owns.

When the user explicitly authorizes landing the selected PRs, land with `scripts/enqueue-pr.sh <PR>` (or
`--stack <bottom> … <top>`); it waits for the required checks, and its preflight refuses a conflict and an
observed `CHANGES_REQUESTED` review decision (`.operator-shared/guides/github-workflow.md`). Required
checks are scoped to the head commit, so retargeting a stacked upper PR keeps the results observed for
that head; the merge queue re-runs them on the rebuilt merge commit and ejects only if that run fails, as
for any PR.
