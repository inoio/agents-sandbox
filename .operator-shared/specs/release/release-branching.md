---
description: 'Contract for the release model — `main` as the source of truth, fixes cherry-picked down (`git cherry-pick -x`) to the single maintained `release/<major>.<minor>` branch, the patch-id containment invariant checked by `git cherry` (not ancestry) before the micro''s own changelog/tag commit and the one prior-micro release commit per shipped micro that legitimately shows as `+`, the micro/minor/major tag roles, the `needs-backport` marker, the `release` skill''s `backport-audit` tag precondition, the nightly reconciliation workflow and its pinned `[Tracker] Missing backports` issue, and that a release tag is refused unless it is on `main` or a release branch.'
read_if: 'Deciding where a release tag or a fix lands, cherry-picking a fix down to a release line, backporting a fix, the `needs-backport` marker, the backport audit or its nightly workflow, protecting a release branch, or changing the release branch name or flow.'
---

# Release branching

## Contract

- **`main` is the source of truth.** New features and non-urgent fixes land there, and every fix that
  must reach a shipped line is **authored on `main` first**. Agents start from `main`; targeting a
  release branch is never their first move.
- **One maintained release branch.** Exactly one `release/<major>.<minor>` line is maintained at a
  time (for example `release/0.6`). Cutting a minor release advances the line to
  `release/<new minor>`; the previous line is dropped, not kept alive. A user pinned to a dropped
  line moves forward and gets no further fix.
- **Fixes flow down, never up.** A fix that affects the shipped line is authored on `main` and
  cherry-picked onto the current line with `git cherry-pick -x`. The branch therefore never holds a
  fix `main` lacks. The down-port unit is the PR's **constituent commits**, cherry-picked in order —
  not the merge commit (`-m 1` would collapse the PR into one commit whose patch-id matches no `main`
  commit and would defeat the invariant check).
- **The containment invariant is patch-id-based, not ancestry.** A cherry-picked commit is a new SHA,
  so `git merge-base --is-ancestor` is the wrong test and reports a false failure. The test is
  `git cherry main release/<X>`: every branch commit must be patch-equivalent to a `main` commit.
- **The invariant is a precondition, not a post-hoc check.** It runs *before* the micro's own
  changelog/tag commit, so that commit is never in scope. But the branch is not otherwise
  commit-free: **every earlier micro already left one branch-local changelog/tag commit on it**, and
  at the next micro that commit is in scope — `git cherry` prints `+` for it. One such commit per
  shipped micro is expected, never a failure.
- **A `+` line is a question, not a failure.** An *unexpected* `+` is one that is neither a prior
  micro's release commit, nor an adapted port (a conflict resolved differently, giving a different
  patch-id), nor an urgent fix authored straight on the branch. The skill surfaces each `+` line for
  the maintainer to confirm "adapted, not missed" and proceeds. A fix authored directly on the branch
  is debt to clear by getting its patch onto `main`. The check is a **tripwire in the skill**, not a
  CI gate.
- **Tag roles.** A **micro** (patch) release is tagged on the current `release/<major>.<minor>`
  branch and contains only fixes cherry-picked from `main`. A **minor** release is tagged on `main`
  and advances the maintenance line to `release/<new minor>`. A **major** release is tagged on `main`
  with the same mechanics as a minor while major is `0`; it is called explicitly and never proposed.
- **Fix branches and the line's fragments.** A down-port carries the PR's `changelog.d/` fragment
  along with the fix (the fragment commit is part of the PR), and the micro's changelog assembly
  consumes it on the branch. The porter then renames the fragment to the backport PR's number — the
  `changelog` gate requires a changed fragment's slug to equal the pull-request number, which the
  source number is not — and appends a line noting the backport. `main` keeps its own copy until its
  next release, so a fix appears in both the micro's notes and the next minor's notes.
- **Push the branch before the tag.** `tag-guard` admits a tag only when the tagged commit is already
  reachable from `origin/main` or a pushed `origin/release/*`, so `release/<major>.<minor>` is created
  and pushed before its first tag. A tag whose commit is not on `main` or a release branch is refused,
  so a tag can never publish a commit that bypassed CI checks.

## The `needs-backport` marker

- `needs-backport` is the **only trigger** for a down-port: it marks a fix that affects a shipped line
  and must be cherry-picked onto the current release branch. A bug without it is intentionally
  `main`-only. It is a marker beside `upstream`, orthogonal to category, state, and priority.
- It is a **permanent record**, like `upstream` — it is not cleared when the port lands. Done-ness is
  decided by patch-id presence, or by a **merged** backport PR that references the fix (which clears
  an adapted port, whose hand-resolved patch-id differs from the source). An **open** backport PR
  does not clear it — it is annotated and de-duplicated, not a clearance — so a stale label cannot
  mask an unported fix and a cleared-then-failed port cannot lose its record.
- The marker's **durable home is the issue**. `scripts/devtool.sh enqueue-pr` also copies it from the linked
  issue onto the PR at enqueue time, but that copy is the convenience, not the record: a PR merged by
  the raw `enqueuePullRequest` mutation or "Merge when ready" never gets the copy. The audit (below)
  therefore reads **both** — merged PRs carrying the label, and merged PRs that close a
  labeled issue — so no merge path loses the marker.

## The release skill's backport checks

The `release` skill runs these as the **tag precondition** for a micro release, before authoring the
micro's changelog/tag commit:

- **`devtool backport-audit`** — the audit. It reports, and `devtool open-backport-pr <n>` creates
  a port (cherry-pick down, open the PR against the branch); the workflow builds devtool once
  outside the checkout and runs both from that binary. Both share
  `internal/devtool/release.LatestBranch` for the newest line and
  the patch-id/commit helpers in `internal/devtool/git`; `gh` responses are decoded as JSON in Go.
  Raw `gh`/git failures propagate stderr and exit status instead of reading as clean. The audit:
  - derives the **expected set** from merged `needs-backport` fixes on `main` — the union of merged
    PRs carrying the label and merged PRs that close a labeled issue, deduplicated by PR number,
    recomputed from scratch and independent of whether any creation step ran;
  - tests **equivalence by patch-id set containment**, not the `cherry-pick -x` trailer — the merge
    queue rebuilds a PR on `main`, so the SHAs `-x` recorded may not exist on `main`, while a
    patch-id is content-based and survives the rebase. A commit whose patch-id is empty changes
    nothing (an empty commit), so it needs no port and is never debt;
  - controls **noise** by skipping a PR merged within a 2-hour grace period;
  - **clears** a finding by patch-id containment **or** by a merged backport PR targeting the line
    that references it (`#<number>` or URL); an open backport PR does not clear it and is instead
    annotated on the debt line, so the porter can skip re-porting a finding whose branch already
    exists;
  - exits `1` when a labeled fix is missing from the latest line, leaving the tag precondition
    unsatisfied — but it no longer blocks by itself: the skill presents the outstanding backports
    (in-flight PRs and unported fixes) and asks, and the maintainer may ship anyway, so an urgent
    security fix is never held up by unrelated ports. An adapted port has a different patch-id, so it
    stays debt until a backport PR referencing the fix **merges**.
  - fails with **exit `2`, never clean**, when an expected-set query comes back at its row cap: `gh`
    returns the newest N rows and silently drops the rest, so a truncated set would read as no debt
    and close the tracker. The same exit covers an unanswerable merge-commit query — a merged
    PR's merge commit absent from the local clone (a stale fetch) would otherwise empty the walked
    range and read as clean — so the run says to fetch and rerun. The caller treats anything but
    `0`/`1` as an operational failure.
- **`git cherry main release/<X>`** — the wrong-direction tripwire described above. Every expected `+`
  line falls into one of four classes: a prior micro's release commit (`chore(release): promote …`, one
  per shipped micro), a porter fragment-rename commit (`chore(changelog): name the backported fragment
  for this PR`, one per backport PR), an adapted port (a conflict resolved differently, so a different
  patch-id), or a fix authored straight on the branch. A mature line prints many `+` lines, not one per
  micro; any other `+` is an unexplained branch commit.

The porter, `devtool open-backport-pr <n>`, skips a source commit whose patch-id is already on the
line, so a partially ported PR (a commit hand-ported earlier, an adapted port) is completed instead of
aborting on an empty cherry-pick. It also skips a commit with an empty patch-id (an empty commit) and
a pick git reports as now empty (the change is present in another form), both with nothing to port; a
real conflict still aborts. A fully ported PR — including one whose every remaining pick came out
empty — is a no-op that pushes nothing and exits `3` (distinct from `0`, which means a branch was
pushed and a PR opened); the workflow reports it as "already fully ported" rather than "opened". After
opening the PR it renames the carried `changelog.d/<n>.*.md` fragments to the backport PR's number,
appends a line noting the backport, and pushes that second commit; matching non-regular fragment
entries (such as symlinks) are refused with exit `4` before any rename or note write, and the note
writer only appends to a regular destination; if that commit or push fails it exits `4`
(the PR exists but fails the `changelog` slug check). Exit `4` is also ambiguous because raw
`gh`/git failures propagate their status and `gh` can itself exit `4` before any PR exists; the
workflow's status-4 message therefore directs operators to stderr and the actual PR state. It
references the tracker as `Part of #<n>`
(non-closing, so merging a backport does not close the tracker) when `BACKPORT_TRACKER_ISSUE` is set.

A porter run that hits a **real conflict** aborts and pushes nothing (exit `1`); it does not resume, so the
skill finishes that port by hand: resolve and `git cherry-pick --continue` (the `-x` trailer is kept), skip a
source commit that is main-only (it touches a subsystem the line does not carry, or the fix's own message says
it was kept out so the pick stays clean — the audit's `missing:<n>` is a patch-id count, not a target, and a
merged backport PR that references the fix clears the finding even when its patch-id differs), then push, open
the PR with the porter's shape, rename the carried `changelog.d/<source number>.*.md` to the backport PR's
number, append a `Backport of #<n> to the <line> line.` line, and push that second commit.

The latest line is the highest-semver `release/<major>.<minor>` among local and origin refs; with no
release branch the audit reports nothing to audit and exits clean.

## Nightly reconciliation

`.github/workflows/backport-audit.yml` is a **non-gating nightly** (a schedule and a manual dispatch,
never a PR check and never a member of `release.needs`). It runs the same audit off `main`, opens the
missing backport PRs, and keeps **one idempotent, pinned `[Tracker] Missing backports` issue** current
— pinned to the top of the issue list while open, body rewritten in place, and unpinned and closed when
the debt clears, rather than failing a scheduled build. A finding that already has an open backport PR
is not re-ported: the tracker lists that PR and waits for a merge. Git's `git cherry`
cannot see a missed port (an absent commit is simply absent), so correctness rests on this reverse
query: enumerate what should be on the branch and verify each is.

## CI and protection

- A `release/*` branch merges through the **same merge queue as `main`**: the queue builds the landed
  batch and runs the seven required checks (`lint`, `test`, `race`, `deadcode`, `changelog`,
  `integration (docker build)`, `hermetic`) there, so a backport is verified before the line moves
  rather than by a post-merge push. `integration` runs for real on the merge group; `hermetic` skips it
  (the PR gate is the verdict). Release branches do not trigger `ci.yml` on push: the queue validated
  the landed SHA, the cache writer is `main`-only, and tags validate the release chain.
- **Protecting the line is a manual admin step**: `protect release branches` must add the `merge_queue`
  rule (`MERGE` method, `ALLGREEN` grouping, up to 5 entries, no bypass actors), require the same seven
  branch checks `protect main` does, and raise `check_response_timeout_minutes` to 120 on both rulesets.
  The msb-shards subspec additionally adds the five `msb` contexts to both rulesets. `release.needs`
  also gates a release tag through `race`, `deadcode`, `integration`, `integration-podman`, and
  `hermetic`, so a tag still refuses a tree that fails them before the ruleset edit lands.
- **A `release/*` PR merges through the queue** like a `main` PR; a direct `gh pr merge <n> --merge` is
  no longer the path once the ruleset change is applied. A required check the changeset makes inert
  reports `SKIPPED` and still satisfies the ruleset, so a wait loop must accept it. A queue failure is
  inspectable from the merge-group run and the PR; applying the persistent `run-integration` and/or
  `run-msb-journeys` label pre-flights the build/journeys on the PR head before re-enqueueing, and the
  labels persist across later `synchronize` pushes until removed.

## Cutting a release

A minor release creates the branch and tags `main` at the same commit — the merged `main` tip that
carries the release commit:

```
repo=$(gh repo view --json nameWithOwner -q .nameWithOwner)
sha=$(gh api "repos/$repo/commits/main" --jq .sha)
gh api "repos/$repo/git/refs" -f ref="refs/heads/release/<major>.<minor>" -f sha="$sha"
gh api "repos/$repo/git/refs" -f ref="refs/tags/vX.Y.Z" -f sha="$sha"
```

A micro release tags the tip of the current `release/<major>.<minor>` branch instead:

```
sha=$(gh api "repos/$repo/commits/release/<major>.<minor>" --jq .sha)
gh api "repos/$repo/git/refs" -f ref="refs/tags/vX.Y.Z" -f sha="$sha"
```

Dropping the previous line is **offered, not automatic**: the `release` skill flags
`release/<old>` for deletion in its sign-off gate after the new line's tag is verified, and the
maintainer confirms. Either push can be done from the host rather than through `gh`. CI then
cross-compiles the targets, publishes the GitHub Release, opens the Homebrew bump PR, and publishes
the docs; verify the release artifacts, the bump PR, and the docs deploy.
