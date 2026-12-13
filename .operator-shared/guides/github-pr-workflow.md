# GitHub PR workflow

Pull requests for `inoio/agents-sandbox` live on GitHub; use the `gh` CLI (it infers the repo from
`git remote -v`). This covers the PR mechanics the issue-workflow guide does not: how a PR lands
through the merge queue, and the two side effects that commonly stall one.

## Merging through the queue

`main` carries a `merge_queue` rule and repo auto-merge is disabled, so `gh pr merge` is refused
("merge strategy is set by the merge queue"). To land a PR:

1. Wait for the seven required checks: `lint`, `test`, `race`, `deadcode`, `changelog`, `hermetic`, and
   `integration (docker build)`. On a harness-sensitive change (an agent profile, the launcher run path, the runner
   image, the SDK adapter, the harness suites, or the module pin) the `msb / msb (nested)` check is required too; on
   any other change that workflow's gate skips it and the skipped check counts as satisfied.
2. Enqueue it once they pass, through the REST async merge pinned to the head SHA (it fails until
   the required checks pass), or the maintainer's "Merge when ready" button:

   ```
   gh api -X PUT "repos/{owner}/{repo}/pulls/<n>/merge-async" -H "X-GitHub-Api-Version: 2026-03-10" \
     -f merge_action=merge_queue -f sha="$(gh pr view <n> --json headRefOid -q .headRefOid)"
   ```

   The GraphQL `enqueuePullRequest` mutation also works for a plain PR but is **refused for a PR that
   was stacked on another one**, which is why the script uses the REST call for every PR.
   `scripts/enqueue-pr.sh <n>` does the wait-and-enqueue in one call, and refuses (non-zero) a PR that
   has merge conflicts, since a conflicted PR runs no checks and the queue will eject it. It also refuses
   a PR whose aggregate review decision requests changes (`reviewDecision: CHANGES_REQUESTED`), naming
   the blocking authors (their latest effective review) when it can identify them so the next step is
   resolving the addressed threads and requesting a re-review. This is a preflight, not a queue guarantee: it stops submission on the
   decision it reads, and on a decision it cannot read, but a decision changed after the read is not
   covered. The decision is GitHub's aggregate, not the newest review — a newer `COMMENTED` review does
   not clear an older `CHANGES_REQUESTED`. It watches exactly the required checks
   (`gh pr checks --required`), so a red advisory check (`codecov/patch`, `mutation`) does
   not hold an enqueue back — only a required check failure does.
3. The queue rebuilds the PR on the current `main` and re-runs the required checks there, so a PR
   that only passed against a stale base is rejected. `integration` and `hermetic` are skipped on the queue ref (a skipped required
   check reports Success), so the queue does not pay the image build or the envelope; the `msb` suite is skipped there
   for the same reason.

**Stacked PRs** land bottom-up, one at a time: `scripts/enqueue-pr.sh --stack <bottom> … <top>` retargets
each PR whose base is the previous PR's branch onto `main` once that one merged, enqueues it, and waits
until it merges, so a PR never enters the queue while the PR under it is still open. The list starts at
the stack's bottom PR. It refuses a PR based on an unmerged branch outside the list, and stops
when the queue drops a PR (three polls outside the queue). The repo does not delete merged branches,
so GitHub does not retarget a manually stacked PR by itself.

Keep an open upper PR based on the lower PR until that one merges. Retargeting it to `main` early widens
its diff by the lower PR's commits, so the required `changelog` check sees the lower PR's fragment and
rejects its slug on the upper PR; `scripts/enqueue-pr.sh` retargets but does not re-run that check. After
the lower merges, retarget the upper PR and `gh pr update-branch` it so its checks run against the
narrower diff.

`gh pr checks <n> --watch` (and `gh run watch`) wait for results in one call — prefer them over a
`sleep`/`gh pr checks` poll loop.

**Iterating on a stack.** Finish the bottom PR's reviewer rounds before pushing the PR above it. Rewriting
the lower branch (amend, force-push) makes the upper branch's commits sit on a parent that no longer
exists in the stack, and it has to be rebuilt:

```
git rebase --onto <new-lower-tip> <old-lower-tip> <upper-branch>
git push --force-with-lease=<upper-branch>:<old-upper-tip> origin <upper-branch>
```

`git rebase --onto` drops merge commits, and `--rebase-merges` does not preserve edits made only in one.
Before rebasing, list them (`git log --merges --oneline <old-lower-tip>..<upper-branch>`), inspect each
with `git show -m <merge>` against each parent, and reapply on the rebuilt branch every intentional edit,
including one that matches a single parent, before pushing. Branches whose only merges came from
`gh pr update-branch` are unaffected. If an edit is missed, the old tip is in the reflog and is the
`--force-with-lease` value.

Required checks are scoped to the head commit: retargeting an upper PR changes its base, not its head, so
the results observed before the retarget remain the checks GitHub requires for that head. The merge
queue re-runs them on the rebuilt merge commit and ejects only if that run fails, as for any PR.

Each rebuild spends a reviewer round on the upper PR, so request its review after the final rebase, not
before. The stacked commits reach `main` through the lower PR's merge, so the upper PR's diff shrinks to
its own commits once the lower one lands.

## Native GitHub stacks

GitHub also models a stack itself: a PR carries a `stack` object (its number, size, position, and
`base.ref`), readable with `gh api repos/{owner}/{repo}/pulls/<n> --jq .stack` and listed with
`gh api repos/{owner}/{repo}/stacks`. The stack's **trunk** is the base branch of its bottom PR
(usually `main`), and every PR is evaluated — and the whole stack lands — against the trunk, not the
branch a mid-stack PR directly targets. A stack rooted on another branch merges into *that* branch, so
a stack whose bottom PR still targets an already-merged feature branch would land there rather than
`main`; retarget the bottom PR first.

Create a native stack by posting its pull requests bottom-first:

```console
gh api --method POST repos/{owner}/{repo}/stacks --input - <<'JSON'
{"pull_requests":[41,42,43]}
JSON
```

The list must be contiguous — every PR after the first targets the branch of the one before it — or the
API rejects it with a 422. It also refuses a stack while any member is in the merge queue, so dequeue each
one first with the GraphQL `dequeuePullRequest` mutation:

```console
gh api graphql -f query='mutation($id:ID!){dequeuePullRequest(input:{id:$id}){mergeQueueEntry{position state}}}' \
  -F id='<pull-request-node-id>'
```

Land the whole stack by async-merging its **top** PR with `merge_action=merge_queue`
(`PUT /repos/{owner}/{repo}/pulls/<top>/merge-async`); GitHub merges the members bottom-up. Wait for the
top PR's required checks to settle before the request: until they do it returns 422 `Required status check
… is in progress`. Before that request, take the guarantees `scripts/enqueue-pr.sh` gives a plain PR and
carry them to the whole stack by hand:

- **Pin every head.** Record each member's `headRefOid` (`gh pr view <n> --json headRefOid`) and wait for
  `gh pr checks <n> --required --watch` on each from the bottom up. The request pins only the top PR's
  SHA, so a lower PR pushed after its watch leaves the top SHA unchanged while its own head runs no
  watched checks; the queue re-runs the members on the rebuilt commits and skips `integration`, `hermetic`
  and the `msb` suite there, so nothing else catches it.
- **Re-read the heads after the watches.** Immediately before the request, read every member's
  `headRefOid` again and refuse if any differs from the recorded value. Repeat the watches for the new
  head, then read again; this is a preflight, not an atomic pin of all members, and a push between the
  last read and the request is not covered.
- **Re-read the decisions after the watches.** GitHub gates the request on the top PR, but a blocking
  review on any member stops the stack, and a member can collect `CHANGES_REQUESTED` while its checks
  run. Read `reviewDecision` for every member (`gh pr view <n> --json reviewDecision`) after the watches,
  not only before them; a member reporting `CHANGES_REQUESTED` — or one whose decision cannot be read —
  stops the landing until its addressed threads are resolved and a re-review clears it, as
  `refuse_if_changes_requested` in `scripts/enqueue-pr.sh` does for a plain PR.

Then confirm the stack actually merged. The `202` from `merge-async` only accepts the request; GitHub
enqueues and merges later, and can fail to enter the queue or drop out. Poll every member until each is
`MERGED`, failing on a closed PR or one that leaves the queue (`isInMergeQueue` false on three
consecutive polls), the same read `wait_merged` in `scripts/enqueue-pr.sh` makes for a PR:

```console
gh api graphql -F owner='{owner}' -F name='{repo}' -F n=<n> \
  -f query='query($owner:String!,$name:String!,$n:Int!){repository(owner:$owner,name:$name){pullRequest(number:$n){state isInMergeQueue}}}' \
  --jq '.data.repository.pullRequest | [.state, .isInMergeQueue] | @tsv'
```

`scripts/enqueue-pr.sh --stack` does all of this per PR (bottom-up) for a manual stack; a native stack has
no per-PR queue entry to drive, which is why the top-PR request needs these checks made by hand.

A PR's base is **fixed while it is in a stack**: `gh pr edit <n> --base main` is refused ("Cannot
change the base branch because the pull request is part of a stack"), and the Stacks API has no
base-changing endpoint. To move the trunk, dissolve the stack and retarget the bottom PR:

```
gh api --method POST repos/{owner}/{repo}/stacks/<stack_number>/unstack   # lift the open PRs
gh pr edit <bottom> --base main
```

Then land the PRs bottom-up as a manual stack with `scripts/enqueue-pr.sh --stack <bottom> … <top>`.
The script refuses the bottom PR when it is based on a merged branch that is not `main` — its base is
neither `main` nor the previous PR's head — so retarget it before running the script. A native stack
left intact lands bottom-up the same way, and GitHub rebases the remaining PRs onto the trunk as each
one merges. (Deleting the stack's base branch also makes GitHub retarget the stack to the default
branch, but a merged branch is not deleted here by convention.)

Changing a PR's base — retargeting it, or dissolving a stack — fires `pull_request` `edited`, which
`ci.yml` does not subscribe to, so its checks do **not** re-run: a red check from before the change
persists until the branch is updated. `gh pr update-branch <n>` merges the current base into the
branch and re-reports the checks, and it also clears the stale-branch `codecov/patch` miss (codecov
measures the head merged with the base, so a branch behind `main` shows a spurious patch miss — see
`specs/testing/test-coverage.md`). `scripts/enqueue-pr.sh` retargets a base but does not update the
branch, so update each upper PR after the one below merges before enqueueing it.

The `changelog` slug gate diffs each PR against the branch it directly targets (the CI job passes
`GH_PR_BASE_REF`), so a mid-stack PR's diff no longer carries the lower PRs' fragments and their slugs
do not trip it. See `specs/ci/ci-pipeline.md`.

## Bot-authored PRs need a workflow approval

A PR opened by the release workflow's `publish` job (the Homebrew formula bump) is authored by
`GITHUB_TOKEN`, so GitHub parks its workflow run at `action_required`: no checks report until a
maintainer approves the run. It then merges through the queue like any other PR. A bot PR that shows
no checks is waiting here, not broken.

## Changelog fragments

A behavior change needs a `changelog.d/<PR-number>.<type>.md` fragment, `<type>` one of
`added`/`changed`/`deprecated`/`docs`/`fixed`; docs-only and test-only changes need none. The
filename's `<slug>` **must equal the pull-request number**, which CI enforces. Create it with the
helper once the PR exists:

```
scripts/new-changelog-fragment.sh <type> '<description>' <PR-number>
```

Before the PR exists, omit the number: the script guesses one past the latest PR or issue (the two
share one number space), so if the guess was wrong, rename the file and update the reference the
script added.

End the fragment text with a `(#<number>)` reference — the PR number when no issue applies, otherwise the
issue number. The script appends it unless the description already ends with one, so when the change
closes an issue, put `(#<issue>)` in the description yourself; the filename's slug is not the
reference.

`make check-local-changes` runs the presence check (`changelog-presence`) locally before you push. It is
the one thing the fast loop adds over `make check`, so when a finalizing `make check` follows, skip the
loop and run the check on its own: `make changelog-presence` while the changes are uncommitted, or
`make changelog-presence MODE=branch` once anything is committed — branch mode diffs the merge base
against the working tree, so it sees committed and uncommitted changes together. Add `BASE=<ref>` when
the branch is not based on `origin/main`, such as a stacked PR; a "base ref unresolvable" message means
nothing was checked. Commit the fragment before you rely on CI, which sees only committed files: once a
fragment is committed, the bare form no longer counts it, so switch to `MODE=branch`. The modes and what
each diff includes are specified in `../specs/ci/quality-gates.md`.
