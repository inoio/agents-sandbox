---
name: handle-pr-feedback
description: Work a set of PRs to mergeable — CI checks, reviewer rounds (CodeRabbit/Greptile), mutation and leftover comments, stacked PRs, review churn, merge-queue enqueueing — improving mergeability without decisions and raising the decisions that are needed.
---

# Handle PR feedback

The goal is to handle CI checks and quality feedback on PRs and getting them mergeable.

## Select the batch

Start from the PRs the user named, or from the open PRs you own (`scripts/devtool.sh pr-review-state --mine --attention`). Skip a PR carrying the `review-churn` label — it is parked for a human — unless the user names it; a named PR is handled under the user's instruction.

Read every PR's state into a file, not a truncated table: `scripts/devtool.sh pr-review-state <PR>...` prints a compact table and the path of a snapshot that pages `reviewThreads` to completion. Never dispatch from a partial thread list. Read each row's `BODY` cell and the snapshot's `review_body` too: a passing `GATE` does not mean CodeRabbit's review body had no findings or failed pre-merge checks (for example a Conventional Commits title check). `review_body.findings` and `review_body.failed_pre_merge_checks` name what to fix or acknowledge; `-` means no non-empty CodeRabbit review body or reviewed summary comment.

A non-trivial PR with no review at its current content is the first gap, and `scripts/devtool.sh pr-review-gate <PR>` names the action that closes it. Mix hosted and non-hosted rounds per the guide's "Order and budget": request CodeRabbit with `scripts/devtool.sh request-coderabbit <PR>` (add `--comment` when the label path is excluded or an explicit re-request is needed). It checks the PR has ≤100 changed files and a CodeRabbit hourly slot is free before it adds the `review-ready` label or comments, and refuses an oversized PR or when both slots are spent; a trivial PR needs no review and gets no request. When both slots are spent or the PR has more than 100 files, request Greptile if this PR has not used its once-per-batch Greptile round yet and no Greptile summary at the current head exists, and otherwise run a delegated round. A delegated record at the head covers an ordinary PR by itself; on a high-risk PR run delegated rounds to converge the fix, but the head you report ready still needs a hosted review (CodeRabbit, the one Greptile round if still available, or a human; if both hosted options are unavailable, report the PR blocked on a hosted review). Never idle waiting for CodeRabbit where a delegated round can cover the round. The request/round can be in flight while the checks run, so start it before waiting on the check watch rather than after it.

Wait for the checks to settle with `scripts/devtool.sh wait-for-checks <PR> <HEAD_SHA>`: it resolves the base branch's effective ruleset required contexts, reads all checks, and treats a required context that has not reported yet as pending, retrying transient API/transport failures with exponential backoff until `--timeout` instead of exhausting a fixed attempt cap, and binds the verdict to the pushed commit's SHA and base branch, refusing a lagging `headRefOid` and stopping if the head or base moves during the wait. Its verdict is scoped to required checks, so advisory failures and superseded/cancelled runs do not fail it; the default scope waits for advisory checks to settle and names any advisory failures on its success line. Pass `--required` while the 20-35 minute advisory mutation sweep runs so mergeability does not wait on it, and inspect the mutation sweep separately once the required checks are green. Don't poll `gh pr checks --required` behind `sleep`s: it burns turns and can read a still-pending or unreported required context as passing.

After the checks settle, inspect the head's advisory quality feedback before reporting the round done; a required-check pass is not a clean advisory report:

- **Patch coverage:** resolve the head's `codecov/patch` check run and read its annotations; they name the uncovered added lines (up to GitHub's annotation cap, so open the Codecov PR link in the check/comment when there may be more). Treat every uncovered added line as a finding under `specs/testing/test-coverage.md`: add tests for reachable lines, delete unreachable branches, or refresh a stale branch and push.
  ```sh
  sha="$(gh pr view <n> --json headRefOid -q .headRefOid)"
  codecov_run="$(gh api "repos/{owner}/{repo}/commits/$sha/check-runs" \
    --jq '.check_runs | map(select(.name == "codecov/patch")) | max_by(.started_at) | .id // empty')"
  if [[ -n "$codecov_run" ]]; then
    gh api "repos/{owner}/{repo}/check-runs/$codecov_run/annotations" \
      --jq '.[] | "\(.path):\(.start_line)-\(.end_line) \(.message)"'
  else
    echo "no codecov/patch check run at $sha"
  fi
  ```
- **Mutation survivors:** read the sticky comment whose marker is `<!-- mutation-sweep -->` and verify its run is for `HEAD_SHA`; download the `mutation-report` artifact when the comment's table is truncated or absent:
  ```sh
  gh api "repos/{owner}/{repo}/issues/<n>/comments" --paginate \
    --jq '.[] | select(.body | contains("<!-- mutation-sweep -->")) | .body'
  sha="$(gh pr view <n> --json headRefOid -q .headRefOid)"
  run="$(gh run list --workflow mutation --commit "$sha" --limit 1 --json databaseId --jq '.[0].databaseId // empty')"
  if [[ -n "$run" ]]; then
    gh run view "$run" --json headSha,status,conclusion --jq '[.headSha, .status, .conclusion] | @tsv'
    gh run watch --compact --exit-status -i 30 "$run"
    report="$(mktemp -d)"
    gh run download "$run" -n mutation-report -D "$report"
    jq -r '.mutants_lived,
      (.files[] | .file_name as $file | .mutations[]
        | select(.status == "LIVED")
        | "\($file):\(.line) \(.type) \(.original) -> \(.replacement)")' \
      "$report/mutation-report.json"
  else
    echo "no mutation run at $sha"
  fi
  ```
  If the comment or run is not for `HEAD_SHA` or the sweep is still pending, continue other work (including the `scripts/devtool.sh wait-for-checks --required` mergeability wait) rather than holding on the advisory job, then inspect the sweep before reporting the round ready; a docs-only PR has no sweep. Triage every LIVED survivor per `specs/ci/mutation-testing.md` (strengthen the test, delete the redundant construct, or record a reason); do not run mutation tests locally.

Await a review round the same way with `scripts/devtool.sh wait-for-review <PR> <sha>`, never a sleep loop: exit 0 means the gate reported a review of the content (`pass (...)`, or a `fail (unresolved-threads|hosted-review-required)`, whose clauses fire only after it found one), or that the PR passed trivially and needs no review, and the printed verdict and thread count are what remains to handle; only a failing verdict carries a `next:` line. The other exits are 3 when the head moved, 4 on a rate-limit notice for this round, 5 when waiting cannot fix the gate (the gate exited 2, or three consecutive `review-read-failed`), 6 on a `Too many files!` skip for this round, and 1 on timeout. Await Greptile's in-place summary with `scripts/devtool.sh wait-for-greptile <PR> <sha>` and adopt it with `--record` (or `--body-file` first), rather than waiting for a second comment.

Before briefing a fix for a red check, confirm the failure is not already fixed on the base or the PR head. Compare the failing file or path with `origin/main` and the PR head (`git log -S '<symbol>' origin/main -- <path>`, `git show origin/main:<path>`; fetch the PR head first, then `git show <pr-head-sha>:<path>`), and put the result in the subagent brief: either "the fix is absent" with the evidence, or "already fixed upstream, re-run/update the branch instead". For an upper member of a stack, read its own base with `gh pr view <n> --json baseRefName`, fetch that branch, and inspect its tip too: a fix that only the lower PR carries is in neither `origin/main` nor the upper PR's head. A red that reproduces only because the branch predates a merged fix otherwise invites a duplicate PR that has to be closed.

Enumerate every unresolved review thread before dispatching: list every thread id from the snapshot's `unresolved_threads` in the subagent brief, require a disposition for each id (fixed with its commit/test, or an explicit reason to leave it), and after each push re-run the snapshot and confirm the unresolved count is zero before requesting re-review. The snapshot is not the whole finding set: resolving a thread hides the reviewer's later replies on it, because GitHub collapses resolved threads and a follow-up posted after the resolution never reopens them. Re-read `gh api "repos/{owner}/{repo}/pulls/<n>/comments" --paginate` and compare within each thread: a reply is open when it is newer than the loop's own last reply in that thread, and a thread the loop never answered is unhandled. Comparing against the loop's latest reply anywhere would miss a reply on thread A that predates the loop's answer on thread B.

Per PR, task a subagent with fixing these issues. Shape the task before dispatch: per-PR fixes go to `implementer-senior`, whose scope covers race or concurrency reasoning, a cross-file redesign, and "invent a deterministic test seam", where a small implementer stalls; review rounds go to `reviewer-senior`. A fix round at a new head gets a fresh implementer with a self-contained brief; resume a session only within the same round and only while its context is small (see the operator instruction's budget). If a subagent has no green commit after roughly 30 minutes, or its own reproducer still fails after two attempts, stop it and re-scope (narrow the task, split it, or dispatch the narrowed part again); do not let it keep spinning. If any decision is needed or appropriate, it shall raise that decision, which you then raise to the user for decision. Mutation runs are expensive, therefore mutations shall be handled by reports without running mutation tests. Kill validation is left to CI. Per PR/subagent, review-fix-loop until done (retasking implementer, fresh reviewer subagent every review round), then push — pushing the fixes is part of the requested work, landing is not.

## Pre-push checks

Run these in order before pushing a fix round:

1. Resolve the PR's base repository and branch once from `gh pr view <n> --json url,baseRefName` (the PR URL names the base repository, and for a stacked or release PR the branch is not `main`), match the `<owner>/<repo>` from the PR URL against a `git remote -v` URL, and fetch the branch into that remote's tracking ref with `scripts/devtool.sh fetch-base <remote> <base-branch>` and pin the fetched commit: `base_ref="$(scripts/devtool.sh fetch-base <remote> <base-branch>)"` then `base="$(git rev-parse "$base_ref^{commit}")"` (the fetch runs with hooks disabled and automatic maintenance suppressed), so both checks evaluate the same snapshot even if another fetch moves the tracking ref. Commit all changes intended for the push, then pass the pinned commit quoted to `scripts/devtool.sh check-base-merge "$base"`. Both it and `coverage-patch` normalize an unprefixed `<base>` to `origin/<base>` and fetch `origin` (resolving a symbolic remote-tracking base such as `origin/HEAD` to its target branch and using the fully qualified tracking ref `devtool fetch-base` prints, so a colliding tag or local branch cannot shadow it), but use a full commit SHA or an explicit non-origin ref as given without fetching it, so fetch the base remote first. It reports when the base is ahead of HEAD and merges the base into a temporary detached worktree to check conflicts and run `make compile-all` on the merged tree; when HEAD already contains the base it exits without compiling, so run `make compile-all` yourself when you need a fresh-base compile check. Only run these checks in a checkout whose working tree, Makefile, and Git configuration you trust: the Git commands honor repository-local configuration, and the default compile command executes the merged tree's Makefile and build scripts with your host account's authority. A passing trial merge means the branch will merge and compile as-is: leave HEAD untouched and push, even when the base is ahead; the merge queue integrates the base. Only when the check reports a conflict or compile failure on the merged tree do you merge or rebase the base into the branch, resolve it, and re-run; rerun the check whenever HEAD changes.
2. When production Go code changed, commit Go, `.codecov.yml`, and `go.mod` changes first so the profile, config, and `BASE...HEAD` describe the same tree (`coverage-patch` rejects uncommitted changes to them, including ignored matches, on a probe that isolates hooks, fsmonitor, and inherited pathspec modes and does not write the index), then run `make coverage-patch BASE="$base"` against the pinned base. Treat every uncovered added line as a finding under `specs/testing/test-coverage.md`: add tests for reachable lines or delete unreachable branches. `coverage-patch` matches renames rather than reporting their existing code as added.

## Review rounds and the gate

The sources, the request order, the records to post, and the freshness rule are in
`.operator-shared/guides/ai-code-review.md`; a round is a hosted reviewer or the delegated review composed
there. Post a delegated or Greptile record with `scripts/devtool.sh pr-review-record <n> delegated|greptile <sha> --body-file
<file>`: it adds the marker and refuses a stale head or a pending review. Request a
round on a settled head, reply on each addressed thread with the fixing commit or test, and resolve it
with `scripts/devtool.sh pr-review-resolve <PR> <THREAD_ID> --reply-file <file>`: it posts the reply, resolves
the thread, submits the PENDING review that would otherwise hide the reply, and prints the thread's path with
the last commit that touched it. To name that commit in the reply itself, run the same command with
`--print-fixing-commit` first: it only reads the thread and prints the path and commit, so the reply file
can quote them before `--reply-file` posts it. Check that commit's diff contains the fix before quoting
it — a later unrelated change to the same file is also the last commit. Run both from the PR's own
worktree, and do not post a reply with `gh api -f body=@file` — `-f` is a literal, so it posts the path itself.

A fix or a simplification invalidates the standing review. Before asking to land a PR, run
`scripts/devtool.sh pr-review-gate <PR>`: it prints `pass`, or the failing clause and the action that closes it.
Obtain what it names; a non-trivial PR is refused at enqueue without it.

When a fresh finding contradicts one you already implemented, split it: a contradiction about *which
behavior is wanted* is the user's decision, raise it; a contradiction about *how to satisfy both* is
review churn, below.

## Review churn

Churn is a review episode whose rounds keep producing one class of finding on one mechanism, and whose
fixes keep adding cases. The loop's only move - address the finding - is additive by construction, so on
a churning PR it manufactures a brittle, oversized solution that a human later replaces.

**Detection.** Recompute this for every PR before dispatching a fix round; three API reads (files,
comments, reviews) and no local state:

```sh
(
  work="$(mktemp -d)" || exit 1
  trap 'rm -rf "$work"' EXIT
  gh api "repos/{owner}/{repo}/pulls/<n>/files" --paginate --slurp > "$work/files" || exit 1
  gh api "repos/{owner}/{repo}/pulls/<n>/comments" --paginate --slurp > "$work/comments" || exit 1
  gh api "repos/{owner}/{repo}/pulls/<n>/reviews" --paginate --slurp > "$work/reviews" || exit 1
  changed="$(gh pr view <n> --json changedFiles -q .changedFiles)" || exit 1
  listed="$(jq '[.[][]] | length' "$work/files")" || exit 1
  [ -n "$changed" ] && [ "$listed" -ge "$changed" ] || {
    echo "listed $listed of $changed changed files; fetch the history and retry" >&2
    exit 1
  }
  jq -nr --slurpfile f "$work/files" --slurpfile c "$work/comments" --slurpfile r "$work/reviews" '
    ($f[0] | [.[][] | .filename]) as $changed
    | ($c[0] | [.[][] | select(.in_reply_to_id == null)]) as $comments
    | ($r[0] | [.[][] | select((.body // "") | test("^\\s*<!--\\s*review-record\\s+source=delegated"))]) as $delegated
    | (($changed + [$comments[].path]) | unique)
    | map(. as $p | {path: $p,
        rounds: (([$comments[] | select(.path == $p) | .pull_request_review_id] | unique | length)
                 + ([$delegated[] | select((.body // "") | contains($p))] | length)),
        threads: ([$comments[] | select(.path == $p)] | length)})
    | sort_by(-.rounds) | .[:3]'
)
```

The candidate set is the PR's changed files plus the paths its comments name, and both counts are summed
before the top path is taken: a path can have delegated rounds alone, and a path with fewer inline comments
can still be the one that churns. The files come from the paginated endpoint and their count is checked
against `changedFiles`, because `gh pr view --json files` stops at 100 and a path beyond it can never reach
the candidate set. The reads run in a subshell with a per-run temp directory and check every command: a
failed `gh` call would otherwise leave an empty file that jq reads as "no churn", fixed paths would let two
concurrent checks read each other's data, and an `EXIT` trap set in the caller's shell would fire when that
shell exits, not when the check ends. Only root comments count, because GitHub files each of the loop's thread
replies under a new review by the loop's account, so replies turn a handful of rounds into dozens and park
a PR early. Delegated rounds carry their findings in one aggregated body and no inline comments, so their
count is a substring match over the records; it counts a record that merely names the path. Run the churn
check when the top path reaches six rounds, or when a finding supersedes an earlier fix on the same path.
Volume alone is not churn: a large PR whose findings spread over many files is converging, and the check
must say so.

**The check.** One bounded deliberation per episode; dispatch it to `reviewer` with the PR number and the
churn path, or run it yourself. Read the path's threads across all rounds and its commits
(`git log --numstat <base>..<head> -- <path>`), and answer:

1. **One class or many?** The same failure surface (a parser, a probe, a rule), or distinct behaviors on
   one file? Distinct means `continue`.
2. **What did the fixes do?** Move the design - narrow a contract, delete a branch - or only add cases?
3. **Is there an obvious simplification?** At least one candidate must meet the bar below.
4. **Which findings are real but out of scope?** Those are deferred, not fixed and not parked.

**The bar.** A candidate qualifies only if it, without widening the PR's scope:

- deletes the mechanism the findings keep patching, because nothing else needs it; or
- closes the input domain: accept a strict subset and reject the rest with an actionable message; or
- delegates or enumerates exhaustively: use the real parser, or a scan that cannot miss a case.

Disqualified: another guard, flag, config key, or special case; a test that emulates a foreign tool; a
candidate that fixes today's findings but leaves the failure surface open. The self-test: **removes lines
or removes a shape of input; if neither, it is not a simplification.**

**Verdicts.** Exactly one per check: `continue`, `simplify`, `defer`, `park`. `defer` may accompany
`simplify` or `park`, but it cannot be the only verdict when a simplification also qualifies.

- **`continue`** - the findings are independent or the fixes moved the design. Resume the loop; no
  comment, no marker. "Large and converging" is a valid verdict.
- **`simplify`** - implement exactly one qualifying candidate in one commit, with the tests that pin the
  narrowed shape. Reply on every thread it supersedes with the commit and one line on what replaced it;
  resolve them. Retarget and update first, then request one review on the settled head. Post
  `<!-- review-churn:check head=<sha> verdict=simplify path=<path> -->` as an issue comment on the PR
  (not a commit comment), so a later check that greps the PR's issue comments finds it. Update the base the
  PR already targets and request the round on the settled head; retarget only after a lower PR in a stack
  merges, since retargeting early pulls the lower PR's diff into this one. One simplification per path per
  episode: after a marker names a path, a second `simplify` there is `park`, while `continue` and `defer`
  stay available for a finding that is not the mechanism the marker names.
- **`defer`** - for each finding that is real and definitely out of scope, file one follow-up issue, reply
  on the thread with its link, and resolve it. Definitely out of scope means all of: the finding describes
  behavior this PR does not change or a capability it explicitly excludes; it is not required by a
  required check, by a spec governing the changed behavior, or by the PR's stated goal (those are fixed);
  and it is concrete enough for someone else to action or decide. The coordinator files it; an implementer
  that meets one mid-round reports it upward instead. Use `gh issue create --title "<area>: <behaviour or
  decision>" --label <bug|chore|documentation|enhancement> --label needs-triage --body <heredoc>`; the
  body carries what was found, where (file and symbol), why it is out of scope, the provenance (PR, head
  sha, thread link), and the acceptance criterion. One issue per root cause, at most three per episode;
  more means the PR's scope was wrong, which is `park`. Deferral does not reset the episode.
- **`park`** - no candidate meets the bar, or a second `simplify` lands on the same path. Post one comment
  with the evidence below, add the `review-churn` label, and drop the PR from the batch: no fix rounds, no
  pushes, no review requests, no check-fixing. It stays open with its branch intact, and the batch report
  names it. Parking is not a question to the user; it is the loop declining to spend more rounds on an
  undecided approach.

**The label** is created once by a maintainer, never by this skill
(`gh label create review-churn --description "Parked: review churn; a human must choose the approach" --color B60205`).
If it is missing, post the comment - its marker still records the verdict - and say so in the batch report:
a later selection reads the label, not the marker.

**The park comment** carries the evidence:

```markdown
<!-- review-churn:check head=<sha> verdict=park path=<path> -->

## Parked: review churn

<N> review rounds have landed on `<path>` since <sha>, and each fix has added a case to <mechanism>
rather than removing one. The findings are one class, not <N> independent ones, so the next round will
find the next case.

Churn check at <head sha>:
- rounds on `<path>`: <n> (<k> of <m> inline threads)
- one class: <one line naming the failure surface>
- candidates: <candidate> - rejected because it <adds a guard / widens scope to ... / moves the emulation
  into the test>; <candidate> - rejected because ...
- no candidate deletes the mechanism, closes the input domain, or delegates to the real parser

A human needs to choose the approach before another round is spent. Nothing here is a request to abandon
the PR; the branch is intact at <sha>. Deferred findings: #<n>, #<n>.
```

A churn check never runs mutation and never requests a mutation run: a simplification removes code, so
CI's own run is the validation. Parking stops check-fixing too. Parking an upper PR of a stack leaves the
lower one alone.

## Before reporting ready

For each PR, all of these hold at the head you report:

- `scripts/devtool.sh wait-for-checks` reports its required checks passing, and every advisory `codecov/patch` finding and mutation LIVED survivor for that head is triaged as above. Neither blocks the merge and no gate checks them, so do this before enqueueing.
- The snapshot has zero unresolved threads and no unread later reply (see above).
- `scripts/devtool.sh pr-review-gate <PR>` passes at that head; a high-risk PR has the hosted review its clause requires.
- The snapshot's `review_body` has no unaddressed finding or failed pre-merge check (for example the PR title must pass the Conventional Commits check); fix or explicitly explain each before reporting done. Check `review_body.at_head`: a body from an older head is stale after a push until the next CodeRabbit review, so verify its findings against the current head instead of assuming the latest body describes it.
- A PR whose only remaining comments are trivial is ready-for-merge: even 1-2 benign minor comments can be acceptable, depending on assessment. Judge by impact: wording/style nits or optional suggestions with no correctness, security, contract, or spec impact need not be fixed; reply with the reason and resolve the thread so the zero-unresolved-threads clause still holds. Major findings, required behavior changes, and anything required by the PR's goal still need a fix or a deferral.

## Batch report

Close the batch with one report, one row per PR: the review source at its head (hosted - CodeRabbit, Greptile, or a human - or delegated), whether the high-risk clause required that review to be hosted, the unresolved thread count, the checks, the latest review-body findings/failed pre-merge checks, and the findings deferred to issues. A green gate does not by itself make a hosted-review-free row mergeable when the prose risk source calls the diff high-risk but the gate's path pattern misses it: the pattern is the subset of that source a path can express. That row names the hosted review it waits on; it is not licence to override a gate verdict.

## Landing

Keep fix rounds in their own commits while a PR is open, and regroup them before landing
(`.operator-shared/guides/github-workflow.md`, "Commits before landing").

When the user explicitly authorizes landing the selected PRs, land with `scripts/devtool.sh enqueue-pr <PR>` (or
`--stack <bottom> … <top>`); it waits for the required checks, and its preflights refuse a conflict, an
observed `CHANGES_REQUESTED` review decision, and a non-trivial PR without a review at its content
(`scripts/devtool.sh pr-review-gate`). Required checks are scoped to the head commit, so retargeting a stacked
upper PR keeps the results observed for that head; the merge queue re-runs them on the rebuilt merge commit
and ejects only if that run fails, as for any PR.
