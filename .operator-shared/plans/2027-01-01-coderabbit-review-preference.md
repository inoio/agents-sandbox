---
description: 'Design for preferring which eligible PR request-coderabbit-review selects: stack depth, functional changes, review-sized diffs, and semantic changes.'
read_if: 'Working on request-coderabbit-review selection or ordering; a preference-score change in internal/devtool/coderabbit.'
---

# CodeRabbit review request preference

## Intent

`request-coderabbit-review` spends one hourly CodeRabbit slot per pass on the first eligible PR in
selection order. Today that order is `review-ready` label, oldest head, lowest PR number. It does not
consider whether a PR is deep in a stack, only changes tests, or has only been rebased since its last
review. Rank eligible PRs so a limited slot is more likely to go to the change that most needs it.

## Goals

- Rank eligible PRs by a small additive score before the existing oldest-head and number tie-breakers.
- Prefer lower stack PRs, larger diffs since the last CodeRabbit review, functional changes over
  test/docs-only changes, and semantic changes over rebase/update-only changes.
- Keep every eligible PR eligible (ranking only, no starvation).
- Show the score and its components in `--list`.
- Degrade preference data to neutral when it cannot be read; a preference failure must not block a
  review request.

## Non-goals

- No hard filtering of test-only or rebase-only PRs.
- No new persistence or local cache; selection stays stateless.
- No change to eligibility rules, allowance handling, label/comment trigger choice, or the settle
  window.

## Approaches considered

1. **Lexicographic sort keys.** Cheapest and deterministic, but one criterion dominates all lower
   ones: a test-only PR one level lower always beats a large functional PR one level higher.
2. **Small point score per signal (chosen).** Each signal contributes bounded points; highest score
   wins, then existing tie-breakers. Lets criteria trade off and makes the order explainable.
3. **Ordered preference passes.** Easy to state, but arbitrary pass boundaries and more code.
4. **Hard filters.** Simple, but starves excluded PRs indefinitely.

## Signals and score

The `review-ready` label stays the first key, preserving today's rule that labelled PRs go first.
Within each label group, sort by score descending, then oldest head, then lowest PR number.

| Signal | Computation | Points |
|---|---|---|
| Stack depth | Follow `baseRefName` through open PR heads to `main`/`release/*`; broken base chain or cycle counts as depth 3. | `-2 * min(depth, 3)` (0 to -6) |
| Functional change | At least one changed file is code (existing classifier) and is not a test path (`_test.go`, `test/`, `tests/`, `testdata/`, `*.test.*`, `*.spec.*`). | `+4` if yes, `0` otherwise |
| Semantic change | Compare the PR contribution at the last CodeRabbit-reviewed head and at the current head, both via `compare/{base}...{sha}` (merge-base diff). Differing file sets or patches means semantic; equal means rebase/update-only. No prior review counts as semantic. | `+3` semantic, `-3` rebase-only |
| Diff size since last review | Sum additions and deletions of files whose current contribution differs from the last reviewed contribution (new files included). No prior review uses the full current PR contribution. | `+4` >=100 lines, `+3` 20-99, `+2` 5-19, `+1` 1-4, `0` otherwise |

Scores are bounded so no single signal drowns the others. The existing head-age order remains the
final discriminator.

## Data and failure behavior

- Stack depth comes from the open-PR list already fetched; no extra call.
- Functional classification reuses the already fetched changed-file list and classifier.
- The current and previous PR contributions come from GitHub's compare API. The previous reviewed
  head is the latest CodeRabbit review or summary anchor for the PR. Each contribution is fetched at
  most once per candidate.
- Any compare or classification failure for a preference signal yields a neutral component (0 for
  that signal, semantic treated as unchanged-neutral rather than rebase-only) and never fails the
  pass. Existing eligibility reads keep their current fail-fast behavior.
- Compare responses are bounded by the existing 100 changed-file eligibility limit.

## Output

`--list` keeps its current action description and appends the score breakdown, e.g.
`PR #12: would label review-ready (score 6: functional +4, stack -0, semantic +3, diff +2)`.
Trigger output stays unchanged.

## Testing

Unit tests in `internal/devtool/coderabbit` cover each score component, score ordering, tie-breakers,
stack-depth chain/cycle handling, rebase-only equivalence, size buckets, neutral fallback on compare
failure, and `--list` output. Extend the existing seam-driven sweep tests without real API calls.
