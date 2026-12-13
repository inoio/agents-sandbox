# Review-churn protocol for the PR feedback loop

**Status:** design spec, not yet implemented. Approach A of the brainstorm (coordinator-side detection,
GitHub as the only state store).

**Goal:** give the `handle-pr-feedback` loop a stop condition for a PR whose review rounds keep producing
the same finding class, so the loop either replaces the mechanism with a stable one or hands the PR to a
human instead of pushing the artifact toward a brittle, oversized solution.

## Why

The loop's only move is *address the finding*. That move is additive by construction: nothing in the loop
asks whether the mechanism being patched should exist. On a PR whose findings are one class, each round
buys one more special case, and the artifact grows until a human replaces the approach.

Merged PRs in this repo show three shapes of that, all with the same cause:

| shape | examples | what ended it |
|---|---|---|
| Hand-approximating a formal language or a foreign tool | #1166 shell pipelines, #1163 YAML scalars, #1005 Dockerfile stage references, #1096 emulating `exhaustruct` v5's directive lookup | closed input rule, exhaustive scan, or delegation to the real parser |
| A rule or policy gaining one predicate per round | #1125 changelog attribution, #1029 login-shell guards, #1059 slot gate | redesign with deletion, or follow-up issues for the missing cases |
| Unbounded doc/spec accretion | #1085 (63 threads on one plan), #1094 (37 on one recipe page) | nothing; landed at exhaustion |

The three redesigns deleted machinery: `2ca1949b` (−407/+101, shell parsing → a pattern scan),
`0ea114dc` (−649/+120, the changelog history collector deleted, presence became a `pull_request` gate),
`6372adda` (a closed single-quoted frontmatter subset instead of a YAML grammar approximation).

Volume alone does not identify churn. #1089 (74 review submissions, 126 inline threads, ~60 commits) is a
large feature whose findings spread over 22 files and are genuinely independent; it converged. The
discriminator is repeated rounds on **one artifact**.

## Definition

**Churn** is a review episode in which successive review rounds produce findings on the same file, the
findings recur on the same mechanism, and every fix to that file has added cases rather than removed them.

Churn is a property of the *episode*, not of the PR: a PR can be large and churn-free, or small and churning.

## Detection

Computed by the coordinator for every PR in the batch, before dispatching an implementer. One API call per
PR, no local state:

```sh
gh api "repos/{owner}/{repo}/pulls/<n>/comments" --paginate --slurp --jq '
  [.[][]] | group_by(.path)
  | map({path: .[0].path,
         rounds: ([.[].pull_request_review_id] | unique | length),
         threads: length})
  | sort_by(-.rounds) | .[:3]'
```

`pull_request_review_id` groups threads by the review that produced them, so `rounds` is the number of
review rounds that commented on that path — the signal, computed from GitHub alone.

The churn signal fires when the top path has `rounds >= 6`. Two accelerators fire it earlier:

- a finding in the current round supersedes a fix already made for an earlier finding on the same path
  (the loop's existing contradiction rule, now an input to this protocol rather than a direct question);
- the PR carries a `review-churn` label (then it is parked, see below — not a check).

Recomputation after a redesign uses the marker comment (§State), not a counter.

## The churn check

A bounded deliberation, one per episode, run by the coordinator (or by a `reviewer` subagent it dispatches
with the PR number and the churn path). It reads the path's threads across all rounds and the commits that
touched it, and answers four questions:

1. **One class or many?** Do the findings describe the same failure surface (the same parser, the same
   probe, the same rule), or distinct behaviors on one file? Distinct behaviors mean `continue`.
2. **What did the fixes do?** Did the fixes move the design (narrow a contract, delete a branch) or only
   add cases? `git log --numstat <base>..<head> -- <path>` shows it.
3. **Is there an obvious simplification?** At least one candidate must meet the bar below.
4. **Which findings are real but out of scope?** Those are deferred (§Defer), not fixed and not parked.

### The bar for "obvious"

A simplification qualifies only if it does one of these, without widening the PR's stated scope:

- **deletes the mechanism** the findings keep patching, because nothing else needs it (`0ea114dc`);
- **closes the input domain**, accepting a strict subset and rejecting the rest with an actionable message
  (`6372adda`);
- **delegates or enumerates exhaustively**, replacing the approximation with the real parser or with a scan
  that cannot miss a case (`2ca1949b`).

Disqualified: adding a guard, flag, config key, or special case; moving the complexity into a test that
emulates a foreign tool (#1096's 950-line emulation); a candidate that fixes today's findings but leaves the
same failure surface open.

The test the agent applies to itself: **does this candidate remove lines or remove a shape of input? If
neither, it is not a simplification.**

## Outcomes

Exactly one verdict per check: `continue`, `simplify`, `defer`, or `park`. `defer` may accompany `simplify`
or `park`; it cannot be the only verdict when a simplification also qualifies.

### `continue`

The findings are independent, or the fixes have been moving the design. Resume the loop; no comment, no
marker. "Large and converging" is a valid verdict — #1089 must reach it.

### `simplify`

Implement exactly one qualifying candidate, in one commit, with the tests that pin the narrowed shape. Then:

- reply on every thread the simplification supersedes with the commit and one line on what replaced it;
- resolve those threads (otherwise the standing `CHANGES_REQUESTED` survives);
- retarget and update first, then request one review on the settled head;
- post the marker comment (§State).

One simplification per episode. If the same path reads `rounds >= 6` again after the marker, the next check
verdict is `park` — the simplification did not hold, and a second attempt is the loop churning itself.

### `defer`

File a follow-up issue for each finding that is real and **definitely out of scope**, then reply on the
thread with the issue link and resolve it. The coordinator files the issue during the check; an implementer
that meets such a finding mid-round reports it upward instead of filing its own.

Definitely out of scope means all of:

- the finding describes behavior this PR does not change (pre-existing), or a capability the PR explicitly
  excludes;
- it is not required by a required check, by a spec governing the changed behavior, or by the PR's own
  stated goal — those are fixed, not deferred;
- it is concrete enough for someone else to action or decide.

Issue conventions:

```sh
gh issue create --title "<area>: <the finding as a behavior or decision>" \
  --label <category> --label needs-triage --body "<heredoc>"
```

- `<category>` is `bug` when the finding describes wrong behavior, `chore` for hygiene or refactors,
  `documentation` for docs, `enhancement` for a missing capability.
- `needs-triage` is the state: the loop can judge scope, not priority or whether the follow-up is wanted.
  No `priority:*`, no `size-*`, no assignee — those belong to maintainer triage
  (`.operator-shared/guides/github-workflow.md`).
- Body: what was found, where (file and symbol), why it is out of scope for this PR, the provenance (PR,
  head sha, thread permalink), and the acceptance criterion when it is known.
- One issue per root cause; group findings that share one. At most three issues per episode — more means the
  PR's scope was wrong, which is `park`.

Deferral does not reset the episode: a churning path with out-of-scope findings still needs `simplify` for
the rest, or parks.

### `park`

The endpoint when no candidate meets the bar, or when a second `simplify` verdict lands on the same path.

1. Post one comment on the PR (§Comment).
2. Add the `review-churn` label.
3. Drop the PR from the batch: no further fix rounds, no pushes, no review requests, no check-fixing. It
   stays open, with its branch intact.
4. Report it in the batch summary as parked; the comment and label are the record for the human.

Parking is not a question to the user — it is the loop declining to spend more rounds on an undecided
approach. The batch report names the PR and the reason so the human can pick it up.

## State

GitHub is the only state store; there is no local file and no script.

- **Parked:** the `review-churn` label. PR selection skips it, and handling a parked PR requires the user to
  name it explicitly.
- **Episode:** a hidden marker in the simplification comment, using the existing convention for machine-read
  PR comments:

  ```html
  <!-- review-churn:check head=<sha> verdict=simplify path=<path> -->
  ```

  A later check greps the PR's issue comments for `review-churn:check` to learn that a simplification
  already happened and on which path. `continue` and `defer` write no marker.

Label (created once by a maintainer, never at runtime):

```sh
gh label create review-churn \
  --description "Parked: review churn; a human must choose the approach" --color B60205
```

The skill must not create labels. If the label is missing, post the comment and say so in the batch report.

## Comment

The park comment carries the evidence, in the shape the human used on #1125:

```markdown
## Parked: review churn

<N> review rounds have landed on `<path>` since <sha>, and each fix has added a case to <mechanism>
rather than removing one. The findings are one class, not <N> independent ones, so the next round will
find the next case.

Churn check at <head sha>:
- rounds on `<path>`: <n> (<k> of <m> inline threads)
- one class: <one line naming the failure surface>
- candidates: <candidate> — rejected because it <adds a guard / widens scope to … / moves the emulation
  into the test>; <candidate> — rejected because …
- no candidate deletes the mechanism, closes the input domain, or delegates to the real parser

A human needs to choose the approach before another round is spent. Nothing here is a request to abandon
the PR; the branch is intact at <sha>. Deferred findings: #<n>, #<n>.
```

## Interaction with existing rules

- **Contradiction.** `SKILL.md` currently stops and raises a question when a fresh finding contradicts one
  already implemented. Split it: a contradiction about *which behavior is wanted* is still the user's
  decision; a contradiction about *how to satisfy both* is churn and runs the check.
- **Review rounds.** A simplification invalidates the round's review, so reply and resolve before
  requesting the next review, and request it on a settled head (retarget and update first). The existing
  rules in `.operator-shared/guides/ai-code-review.md` stand unchanged.
- **Stacked PRs.** Parking an upper PR leaves the lower one alone. A simplification on a lower PR moves its
  head, so the upper PR's check results are stale after retarget — re-run them, do not reuse them.
- **Checks and mutation.** Parking stops check-fixing too. A churn check never runs mutation and never
  requests a mutation run; the simplification removes code, so CI's own run is the validation.
- **Explicit user instruction.** A user who names a parked PR is asking to handle it; the label is a
  default for batch assembly, not a veto.

## Non-goals

- No `scripts/…` detector: the signal is one `gh` call, and #1166 added and then dropped its own
  state-snapshot script.
- No local journal, lock, or per-PR worktree state.
- No automatic close, branch deletion, or rewrite beyond the one simplification.
- No parking on volume alone, and no parking without a recorded candidate list.
- No more than one simplification per episode, and no second attempt after it fails.

## Implementation surface

- `.agents/skills/handle-pr-feedback/SKILL.md` — a "Review churn" section: detection, the check, the bar,
  the four verdicts, the label, the defer and park mechanics. The procedure stays short and points at the
  guide for the signal computation.
- `.operator-shared/guides/ai-code-review.md` — the signal mechanics (rounds per path from
  `pull_request_review_id`, the `git log --numstat` check), the marker convention, and the label.
- `.operator-shared/guides/github-workflow.md` — `review-churn` in the PR label vocabulary, with the
  creation command.
- A `changelog.d/<pr>.chore.md` fragment: `.agents/skills/` is not in the changelog check's docs-only
  exemption, so the skill change needs one (`.operator-shared/` alone would not).

## Acceptance criteria

1. A PR with `rounds >= 6` on one path gets a churn check before another fix round is dispatched.
2. The check produces exactly one of the four verdicts, and a `simplify` verdict names a candidate that
   removes lines or closes the input domain.
3. A parked PR carries the `review-churn` label, the comment above, and is skipped by the next batch's PR
   selection.
4. A deferred finding produces one issue with a category label and `needs-triage`, and its thread carries
   the issue link and is resolved.
5. A large, converging PR (#1089-shaped: many rounds spread over many files) gets `continue`, not a park.
