---
description: 'The GitHub workflow for this repo - the `gh` issue conventions and triage label vocabulary, and the PR mechanics: landing through the merge queue (also a stack of PRs, bottom-up), native stacks, and the `GITHUB_TOKEN` bot-PR approval.'
read_if: 'Creating, reading, labeling, or closing a GitHub issue; resolving the label vocabulary the `maintain` skill uses; opening, merging, or troubleshooting a PR; enqueueing one into the merge queue or landing stacked PRs; a bot PR that reports no checks; or naming a `changelog.d/` fragment before the PR number is known.'
---

# GitHub workflow

This repo (`inoio/agents-sandbox`) tracks issues, specs, and pull requests on GitHub. Use the `gh` CLI
for every operation; it infers the repo from `git remote -v`. This is the tracker the `maintain` skill
reads from and writes to, and the PR mechanics it needs: how a PR lands through the merge queue, and
the two side effects that commonly stall one.

## Issues

### Conventions

- **Create**: `gh issue create --title "..." --body "..."` (heredoc for multi-line bodies).
- **Read**: `gh issue view <number> --comments`, filtering with `jq`; fetch labels too.
- **List**: `gh issue list --state open --json number,title,body,labels,comments --jq '...'` with
  `--label` / `--state` filters.
- **Comment**: `gh issue comment <number> --body "..."`
- **Labels**: `gh issue edit <number> --add-label "..."` / `--remove-label "..."`
- **Close**: `gh issue close <number> --comment "..."`

GitHub shares one number space across issues and PRs, so a bare `#42` may be either: resolve with
`gh pr view 42` and fall back to `gh issue view 42`.

### Triage label vocabulary

The `maintain` skill's state machine maps onto these actual repo labels:

- **Category** (exactly one): `bug`, `enhancement`, `chore`, `documentation`.
- **State** (exactly one): `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`,
  `wontfix`.
- **Markers** (orthogonal to category and state; each at most once, independently of the other):
  - `upstream` — depends on an external project (microsandbox, opencode, …). An `upstream`-marked issue
    **may omit the state role**: the maintainer does not require one for it (an external dependency is
    not a triage stage). Issues that do carry a state keep it.
  - `needs-backport` — the fix must also land on the current `release/<major>.<minor>` line (see
    [`specs/release/release-branching.md`](../specs/release/release-branching.md)). It is the **only
    trigger** for a port: a bug without it is intentionally `main`-only. The marker is a **permanent
    record** — it is not cleared when the port lands; the nightly `backport-audit` workflow decides
    done-ness by patch-id presence or by a merged backport PR that references the fix. The issue is
     the marker's **durable home**: `scripts/devtool.sh enqueue-pr`
    also copies it onto the PR at enqueue, but only one of the three documented merge paths runs that
    command, so the audit reads **both** the merged PRs carrying the label and the merged PRs that
    close a labeled issue (see [Pull requests](#pull-requests)).

  An issue may carry both markers: they are independent axes (an upstream-blocked fix that also needs a
  port carries `upstream` and `needs-backport`).
- **Priority** (orthogonal, not part of the state machine): `priority:critical`, `priority:high`,
  `priority:medium`, `priority:low` (rubric in `.agents/skills/maintain/PRIORITIES.md`).
- **Size** (orthogonal, at most one): `size-xs`, `size-s`, `size-m`, `size-l`, `size-xl` — an effort
  estimate for the work, not an urgency (rubric in `.agents/skills/maintain/SIZES.md`).
- **Maintainer-only**: `security`.

The marker labels are repo-level and created once by a maintainer:

```
gh label create upstream --description "Depends on an external project" --color 5319E7
gh label create needs-backport --description "Fix must also land on the current release branch" --color 1D76DB
```

Dependabot's ecosystem labels (`dependencies`, `github_actions`, `go`) belong to PRs, which this repo
does not triage.

### External pull requests

**Not a request surface.** Non-dependabot PRs are not a maintenance target; `maintain` handles only
dependabot PRs. To triage a named PR anyway, ask the maintainer first.

### When a skill says "publish to the issue tracker"

Create a GitHub issue. **"Fetch the relevant ticket"** → `gh issue view <number> --comments`.

## Pull requests

### PR labels

Two labels gate review behaviour, both repo-scoped and created once by a maintainer:

- `review-ready` starts one CodeRabbit review on the labelled PR (`.coderabbit.yaml` sets
  `auto_review.enabled: false` with this label), and `review-ready` on a `release/*` backport from
  `github-actions[bot]` does nothing (the bot is in `ignore_usernames`). Once a non-trivial PR is pushed
  and its non-hosted review rounds leave no major feedback, the loop adds this label when a CodeRabbit
  hourly slot is free so CodeRabbit picks up the hosted review automatically; a trivial PR needs no review
  and gets no label.
- `review-churn` marks a PR parked by the feedback loop: its review rounds kept re-finding one
  mechanism and a human must choose the approach. PR selection skips it unless the user names the PR.
  Create it once:

  ```sh
  gh label create review-churn \
    --description "Parked: review churn; a human must choose the approach" --color B60205
  ```

### Commits before landing

`main` takes merge commits only, so every commit on a branch lands in its history.

- **While the PR is open**, add each review round, CI fix, or test follow-up as its own commit, so a reviewer
  sees what changed since the last look.
- **Before enqueueing**, regroup the branch into commits that each describe one change of the result. No
  review-round or fixup commit reaches `main`.
- Rewrite from the merge base with the PR's **own base branch** (`git merge-base origin/<base> HEAD`). The base
  branch's tip is wrong once it has moved, since resetting to it reverts what merged since. Confirm
  `git diff <old-head> HEAD` is empty and push with `--force-with-lease=<branch>:<old-head>`.
- On a single PR, a rewrite that leaves the content unchanged keeps the recorded review
  ([freshness](../specs/ci/review-gate.md#freshness)). The checks run again on the new head.
- **In a stack**, regroup the lower branch and rebuild the branches above it (see **Iterating on a stack**)
  before requesting the upper PR's review, and always before the lower PR lands: otherwise the old commits reach
  `main` through the upper PR. An upper PR reviewed before the rewrite may need a new review.
- **Backports** to `release/*` keep their cherry-picked commits, which the release containment check matches by
  patch.
- Replies on review threads may then name commits that are no longer on the branch.

### Merging through the queue

`main` carries a `merge_queue` rule (and `protect release branches` must gain the same rule as a
manual admin step; until then `release/*` has no queue and no post-merge CI) and repo auto-merge is
disabled, so `gh pr merge` is refused ("merge strategy is set by the merge queue"). To land a PR:

1. Wait for the seven required checks: `lint`, `test`, `race`, `deadcode`, `changelog`, `hermetic`, and
   `integration (docker build)`. The `msb` PR workflow's smoke and journeys shard jobs are opt-in preflights, not
   required checks: the journeys shards (`msb (journeys, group-a) / msb (nested)` and
   `msb (journeys, group-b) / msb (nested)`, replacing the old single `msb (journeys) / msb (nested)` context)
   run only with the persistent `run-msb-journeys` label and must not be added to the ruleset, and the smoke
   context `msb (smoke) / msb (nested)` is unsafe to require because a skipped reusable-workflow caller may not
   report its nested context. If an msb result must be required, gate it through a non-matrix fixed-name job with
   `if: always()` that checks the suite jobs' results and require only that job.
2. Enqueue it once they pass, through the REST async merge pinned to the head SHA (it fails until
   the required checks pass), or the maintainer's "Merge when ready" button:

   ```
   gh api -X PUT "repos/{owner}/{repo}/pulls/<n>/merge-async" -H "X-GitHub-Api-Version: 2026-03-10" \
     -f merge_action=merge_queue -f sha="$(gh pr view <n> --json headRefOid -q .headRefOid)"
   ```

   The GraphQL `enqueuePullRequest` mutation also works for a plain PR but is **refused for a PR that
   was stacked on another one**, which is why the command uses the REST call for every PR.
   `scripts/devtool.sh enqueue-pr <n>` does the wait-and-enqueue in one call; `--force` skips the check wait
   and submits the current head immediately (the conflict and review preflights still run, and the queue
   still runs the required checks on its merge ref). It refuses (non-zero) a PR that
   has merge conflicts, since a conflicted PR runs no checks and the queue will eject it. It also refuses
   a PR whose aggregate review decision requests changes (`reviewDecision: CHANGES_REQUESTED`), naming
   the blocking authors (their latest effective review) when it can identify them so the next step is
   resolving the addressed threads and requesting a re-review. This is a preflight, not a queue guarantee: it stops submission on the
   decision it reads, and on a decision it cannot read, but a decision changed after the read is not
   covered. The decision is GitHub's aggregate, not the newest review — a newer `COMMENTED` review does
   not clear an older `CHANGES_REQUESTED`. It also refuses a non-trivial PR that carries no review of
   its current content: `scripts/devtool.sh pr-review-gate <n>` makes that decision, and its clauses, accepted
   sources, records, and freshness rule are in [the review gate](../specs/ci/review-gate.md) and the
   [review guide](ai-code-review.md). For a single PR, `--skip-review-gate` explicitly skips that
   review-gate preflight and prints a warning; merge conflicts and `CHANGES_REQUESTED` still refuse. It
   resolves the base branch's effective ruleset contexts and polls all checks, treating an unreported
   required context as pending; a red or pending advisory check (`codecov/patch`, `mutation`) does not
   hold an enqueue back — only a required check failure or unsettled required check does. `--force` also
   works with `--stack` and `--native-stack`.
3. The queue rebuilds the PR on the current `main` and re-runs the required checks there, so a PR
   that only passed against a stale base is rejected. `integration` runs for real on the queue ref; `hermetic` is
   skipped there (a skipped required check reports Success), so the queue does not pay the envelope, and the `msb` suite
   jobs are skipped there for the same reason until the shards subspec moves journeys onto the queue. A queue failure is
   inspectable from the merge-group run and the PR; applying the persistent `run-integration` label pre-flights the
   build on the PR head before re-enqueueing, and the label stays until removed.

**Stacked PRs** land bottom-up, one at a time: `scripts/devtool.sh enqueue-pr --stack <bottom> … <top>` retargets
each PR whose base is the previous PR's branch onto `main` once that one merged, enqueues it, and waits
until it merges, so a PR never enters the queue while the PR under it is still open. The list starts at
the stack's bottom PR. It refuses a PR based on an unmerged branch outside the list, and stops
when the queue drops a PR (three polls outside the queue). The repo does not delete merged branches,
so GitHub does not retarget a manually stacked PR by itself. A native stack (GitHub's stacked pull
requests) has no per-PR queue entry: land it with `--native-stack`, below.

Keep an open upper PR based on the lower PR until that one merges. Retargeting it to `main` early widens
its diff by the lower PR's commits, so the required `changelog` check sees the lower PR's fragment and
rejects its slug on the upper PR; `scripts/devtool.sh enqueue-pr` retargets but does not re-run that check. After
the lower merges, retarget the upper PR and `gh pr update-branch` it so its checks run against the
narrower diff.

`scripts/devtool.sh wait-for-checks <n> <sha>` waits for a PR's checks in one call, binding a required-check
verdict to the pushed head and base branch; it resolves the base branch's effective ruleset contexts,
reads all checks, and treats a required context that has not reported yet as pending, retrying transport,
API, and parse failures with exponential backoff until the timeout. It still waits for advisory checks by
default and names any advisory failure; `--required` ignores advisory pending checks and output (use it
while the advisory mutation sweep runs). Pass the full 40-character head SHA and the space-separated
`--timeout <SECONDS>` form (`--timeout=1800` is rejected with a usage error). The wait can exceed a few
minutes: start it in the background and do other work instead of blocking a turn, or use a bounded
foreground wait. `gh pr checks <n> --required --watch` can exit before required checks have reported;
use `scripts/devtool.sh wait-for-checks` or `gh run watch` instead of a `sleep`/`gh pr checks` poll loop,
including manual `sleep N; gh pr checks` loops.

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
the existing results stay attached to that head. Retargeting does not establish which checks the new
base requires: read the landing base's required-check set after retargeting and watch that set before
enqueueing. The merge queue re-runs them on the rebuilt merge commit and ejects only if that run fails,
as for any PR.

Each rebuild spends a reviewer round on the upper PR, so request its review after the final rebase, not
before. The stacked commits reach `main` through the lower PR's merge, so the upper PR's diff shrinks to
its own commits once the lower one lands.

### Native GitHub stacks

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

Land it with `scripts/devtool.sh enqueue-pr --native-stack <PR>` — any member of the stack; the command reads
`pulls/<PR>.stack` and `stacks/<n>`, so membership and order come from GitHub rather than from the
caller. A native stack has no per-PR queue entry — the landing is requested through its top pending
member, and that request pins only the top head — so the command carries the guarantees a plain PR gets
to every pending member:

- It watches each pending member's required checks from the bottom up and stops on the first failure.
  The queue re-runs the members on the ref it builds and skips `hermetic` and the `msb` suite jobs
  there, so these watches are the only place those pass.
- It pins each watched head, re-reads every member's head before the request, and re-reads every
  member's `reviewDecision`: a member pushed or blocked while the other members' checks ran would
  otherwise land unwatched, since GitHub gates the request on the top PR alone.
- It requests the landing with `merge-async` pinned to the recorded top head and waits for the pending
  members, failing on a member closed without merging or one dropped from the queue.

A member already merged is skipped, so a re-run after a partial landing continues with what is left. A
member closed without merging stops the landing. The re-reads are a preflight, not an atomic pin: a push
between the last read and the request is not covered, exactly as for a single PR.
`scripts/devtool.sh enqueue-pr --stack` is the manual-stack counterpart, landing one PR at a time.

A PR's base is **fixed while it is in a stack**: `gh pr edit <n> --base main` is refused ("Cannot
change the base branch because the pull request is part of a stack"), and the Stacks API has no
base-changing endpoint. To move the trunk, dissolve the stack and retarget the bottom PR:

```
gh api --method POST repos/{owner}/{repo}/stacks/<stack_number>/unstack   # lift the open PRs
gh pr edit <bottom> --base main
```

Then land the PRs bottom-up as a manual stack with `scripts/devtool.sh enqueue-pr --stack <bottom> … <top>`.
The command refuses the bottom PR when it is based on a merged branch that is not `main` — its base is
neither `main` nor the previous PR's head — so retarget it before running the command. A stack left
intact lands with `--native-stack` instead, and GitHub rebases the remaining PRs onto the trunk as each
one merges. (Deleting the stack's base branch also makes GitHub retarget the stack to the default
branch, but a merged branch is not deleted here by convention.)

Changing a PR's base — retargeting it, or dissolving a stack — fires `pull_request` `edited`, which
`ci.yml` does not subscribe to, so its checks do **not** re-run: a red check from before the change
persists until the branch is updated. `gh pr update-branch <n>` merges the current base into the
branch and re-reports the checks, and it also clears the stale-branch `codecov/patch` miss (codecov
measures the head merged with the base, so a branch behind `main` shows a spurious patch miss — see
`specs/testing/test-coverage.md`). `scripts/devtool.sh update-prs [<n>...]` runs that across your open
pull requests (or the named ones), updating bases before dependents so a stack updates bottom-up and
reporting conflicts and failures with a non-zero exit; it creates merge commits and re-runs CI on each
updated PR. `scripts/devtool.sh enqueue-pr` retargets a base but does not update the branch, so update
each upper PR after the one below merges before enqueueing it.

The `changelog` slug gate diffs each PR against the branch it directly targets (the CI job passes
`GH_PR_BASE_REF`), so a mid-stack PR's diff no longer carries the lower PRs' fragments and their slugs
do not trip it. See `specs/ci/changelog-fragments.md`.

### Bot-authored PRs need a workflow approval

A PR opened by the release workflow's `publish` job (the Homebrew formula bump) is authored by
`GITHUB_TOKEN`, so GitHub parks its workflow run at `action_required`: no checks report until a
maintainer approves the run. It then merges through the queue like any other PR. A bot PR that shows
no checks is waiting here, not broken.

### Changelog fragments

A behavior change needs a `changelog.d/<PR-number>.<type>.md` fragment, `<type>` one of
`added`/`changed`/`deprecated`/`docs`/`fixed`; docs-only and test-only changes need none. The
filename's `<slug>` **must equal the pull-request number**, which CI enforces. Create it with the
helper once the PR exists:

```
./scripts/devtool.sh new-changelog-fragment <type> '<description>' <PR-number>
```

Before the PR exists, omit the number: the command guesses one past the latest PR or issue (the two
share one number space), so if the guess was wrong, rename the file and update the reference the
command added.

End the fragment text with a `(#<number>)` reference — the PR number when no issue applies, otherwise the
issue number. The command appends it unless the description already ends with one, so when the change
closes an issue, put `(#<issue>)` in the description yourself; the filename's slug is not the
reference.

`make check-local-changes` runs the presence check (`changelog-presence`) locally before you push. It is
the one thing the fast loop adds over `make check`, so when a finalizing `make check` follows, skip the
loop and run the check on its own: `make changelog-presence` while the changes are uncommitted, or
`make changelog-presence MODE=branch` once anything is committed — branch mode diffs the merge base
against the working tree, so it sees committed and uncommitted changes together and checks each added
fragment's slug against the branch's PR (auto-detected through `gh`, or `PR=<n>`). Editing a fragment
already on the base is allowed but does not count as the change's own. Add `BASE=<ref>` when
the branch is not based on `origin/main`, such as a stacked PR; a "base ref unresolvable" message means
nothing was checked. Commit the fragment before you rely on CI, which sees only committed files: once a
fragment is committed, the bare form no longer counts it, so switch to `MODE=branch`. The modes and what
each diff includes are specified in `../specs/ci/quality-gates.md`.
